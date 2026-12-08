# Deploy lên Kubernetes / k3s

Hướng dẫn đi từ một máy chủ trống tới một cluster k3s chạy chat-go, có Argo CD, HPA, PDB, NetworkPolicy, SLO alert, và rollout không mất tin. Đưa ra Internet qua Cloudflare được viết riêng ở [deployment-cloudflare.md](deployment-cloudflare.md).

> **Đã kiểm chứng:** image chạy được với root filesystem chỉ đọc. Hai overlay render được bằng `kubectl kustomize` và qua `kubeconform -strict` (40/40 resource hợp lệ; 2 CRD là PodMonitor và PrometheusRule được bỏ qua schema). **Chưa** apply lên một cluster thật trong lúc viết tài liệu, vì máy phát triển không chạy được kind/k3s-in-docker. Lần deploy đầu tiên hãy làm theo checklist ở §9.

## 1. Bố cục manifest

```
deploy/
├── k8s/
│   ├── base/                      # app: dùng chung mọi môi trường
│   │   ├── namespace.yaml         # chat
│   │   ├── config.yaml            # ConfigMap chat-config (không bí mật)
│   │   ├── secret.example.yaml    # mẫu Secret chat-secrets (KHÔNG được apply)
│   │   ├── migrate-job.yaml       # Job migrate --force (Argo CD PreSync hook)
│   │   ├── gateway.yaml           # Deployment + Service + PDB + HPA
│   │   ├── relay.yaml             # outbox:relay ×2 (leader + standby)
│   │   ├── fanout.yaml            # fanout:work ×3
│   │   ├── worker.yaml            # queue:work ×2
│   │   ├── scheduler.yaml         # CronJob schedule:run
│   │   └── networkpolicy.yaml     # default-deny ingress + allow-list
│   ├── infra/                     # Postgres, Valkey, Redpanda 1 replica (k3s/dev)
│   ├── components/
│   │   ├── ingress-traefik/       # Ingress cho Traefik của k3s
│   │   ├── cloudflared/           # Cloudflare Tunnel (2 replica)
│   │   └── monitoring/            # PodMonitor + PrometheusRule (SLO burn-rate)
│   └── overlays/
│       ├── k3s/                   # base + infra + traefik, replica nhỏ
│       └── production/            # base + cloudflared + monitoring, dịch vụ managed
└── argocd/application.yaml        # Argo CD Application → overlays/k3s
```

Xem kết quả render: `make k8s-render`. Kiểm tra hợp lệ: `make k8s-validate`.

## 2. Các workload và lý do cấu hình

| Workload | Kind | Replica | Điểm chính |
|---|---|---|---|
| `chat-gateway` | Deployment | 3 → 12 (HPA) | `NODE_ID` = tên pod (`POD_NAME`). `preStop sleep 3`, `terminationGracePeriodSeconds: 45`. Topology spread theo node. `maxUnavailable: 0, maxSurge: 1` |
| `chat-relay` | Deployment | 2 | Một leader nhờ advisory lock, bản kia là standby nóng |
| `chat-fanout` | Deployment | 3 | ≤ `KAFKA_PARTITIONS` (12). Consumer group tự chia partition |
| `chat-worker` | Deployment | 2 | Job push |
| `chat-scheduler` | CronJob `* * * * *` | — | `schedule:run`, `concurrencyPolicy: Forbid` |
| `chat-migrate` | Job (PreSync) | — | Chạy trước mỗi lần sync của Argo CD |

**Gateway là Deployment, không phải StatefulSet** ([ADR-3](adr/0003-gateway-routing.md)). Danh tính của node chỉ được dùng làm khoá trong Valkey (`route:u:*`, `gw:{node}`). Pod mới mang tên mới thì cũng không sao: route cũ hết hạn theo `node:alive` (15 s), và client kết nối lại thì đăng ký route mới. StatefulSet chỉ làm rollout chậm hơn (tuần tự) mà không đem lại gì.

**Bảo mật pod:** `runAsNonRoot`, `seccompProfile: RuntimeDefault`, `readOnlyRootFilesystem`, drop ALL capability. Gateway và worker mount `emptyDir` vào `/app/storage`. Image là `distroless/static:nonroot`, 28 MB.

**Probe:** readiness và liveness đều dùng `GET /up` (route health của Laravel for Go).

## 3. Rollout không mất tin

Trình tự khi Deployment thay một pod gateway:

1. Pod mới (surge) Ready, rồi pod cũ bị đánh dấu Terminating.
2. Hai việc diễn ra song song: endpoint của pod cũ bị gỡ khỏi Service, và `preStop: sleep 3` chạy. Ba giây này đủ để kube-proxy, Traefik và cloudflared ngừng gửi kết nối mới tới pod cũ.
3. SIGTERM. `Hub.Drain` gửi `reconnect {retry_after_ms}` cho từng kết nối, rải đều trong `WS_DRAIN_WINDOW=10s`. Kết nối mới vào pod cũ nhận `503`.
4. Client kết nối lại tới pod khác, sync, và gửi lại các tin pending.
5. Laravel chờ tối đa `SERVER_SHUTDOWN_TIMEOUT=30` giây cho các request còn mở, rồi thoát.
6. Ràng buộc thời gian: 3 + 10 + 30 = 43 < `terminationGracePeriodSeconds: 45`.

`PodDisruptionBudget maxUnavailable: 1` bảo đảm drain node (nâng cấp k3s) cũng chỉ lấy đi một gateway mỗi lúc. HPA scale down chậm (1 pod mỗi 5 phút, cửa sổ ổn định 10 phút), vì mỗi lần giảm một pod là một lần di chuyển cả chục nghìn kết nối.

`fanout:work` và `outbox:relay` thoát gọn khi nhận SIGTERM: commit offset, rời consumer group trong ≤ 5 s, nhả advisory lock khi transaction kết thúc. Mất một bản bất kỳ chỉ làm chậm, không làm mất tin.

## 4. Chuẩn bị cluster k3s

```bash
# Máy chủ (Ubuntu 24.04, 4 vCPU / 8 GB là đủ cho thử nghiệm)
curl -sfL https://get.k3s.io | sh -s - --write-kubeconfig-mode 644
export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
kubectl get nodes

# Thêm node (tuỳ chọn): lấy token ở /var/lib/rancher/k3s/server/node-token
curl -sfL https://get.k3s.io | K3S_URL=https://<server>:6443 K3S_TOKEN=<token> sh -
```

k3s cài sẵn Traefik (ingress), ServiceLB, local-path (StorageClass mặc định, dùng cho PVC của Postgres/Redpanda) và **thực thi NetworkPolicy** (kube-router), nên không cần cài thêm CNI.

Tăng giới hạn file descriptor cho node giữ nhiều WebSocket:

```bash
cat <<'EOF' | sudo tee /etc/sysctl.d/90-chat.conf
fs.file-max = 2097152
net.core.somaxconn = 8192
net.ipv4.tcp_max_syn_backlog = 8192
EOF
sudo sysctl --system
# containerd của k3s mặc định LimitNOFILE=infinity; kiểm tra:
systemctl show k3s -p LimitNOFILE
```

## 5. Image

CI (`.github/workflows/ci.yml`) build và push `ghcr.io/<owner>/chat-go:<sha>` cùng `:latest` mỗi lần push vào `main`. Build tay:

```bash
docker build -t ghcr.io/<owner>/chat-go:$(git rev-parse --short HEAD) .
docker push ghcr.io/<owner>/chat-go:$(git rev-parse --short HEAD)
```

Image mặc định trong `deploy/k8s/*/kustomization.yaml` là `ghcr.io/huydevct/chat-go`, và `deploy/argocd/application.yaml` trỏ tới `github.com/huydevct/chat-go`. Fork sang tài khoản khác thì sửa hai chỗ này. Ghim tag theo commit:

```bash
cd deploy/k8s/overlays/k3s && kustomize edit set image chat-go=ghcr.io/<owner>/chat-go:<sha>
```

Nếu package GHCR để private, tạo `imagePullSecret`:

```bash
kubectl -n chat create secret docker-registry ghcr --docker-server=ghcr.io \
  --docker-username=<user> --docker-password=<PAT read:packages>
# rồi thêm imagePullSecrets: [{name: ghcr}] (patch trong overlay)
```

## 6. Secret

Không commit secret. Tạo bằng tay hoặc qua Sealed Secrets / External Secrets:

```bash
kubectl create namespace chat
kubectl -n chat create secret generic chat-secrets \
  --from-literal=APP_KEY="base64:$(head -c32 /dev/urandom | base64)" \
  --from-literal=JWT_SECRET="$(head -c48 /dev/urandom | base64)" \
  --from-literal=DATABASE_URL='postgres://chat:<mật-khẩu>@postgres:5432/chat' \
  --from-literal=REDIS_URL='redis://valkey:6379'
```

Overlay k3s tự sinh Secret `chat-infra` (`POSTGRES_PASSWORD=change-me-k3s`) cho Postgres chạy trong cluster. **Đổi giá trị này** trong `overlays/k3s/kustomization.yaml`, và đặt cùng mật khẩu đó trong `DATABASE_URL`.

Với **Sealed Secrets**:

```bash
kubectl apply -f https://github.com/bitnami-labs/sealed-secrets/releases/latest/download/controller.yaml
kubectl -n chat create secret generic chat-secrets --dry-run=client -o yaml --from-literal=… \
  | kubeseal -o yaml > deploy/k8s/overlays/k3s/chat-secrets.sealed.yaml
# thêm file vào resources của overlay rồi commit (an toàn: chỉ controller giải mã được)
```

## 7. Cài đặt

### Cách A: kubectl (đơn giản nhất)

```bash
# sửa APP_URL, WS_ALLOWED_ORIGINS trong base/config.yaml (hoặc patch trong overlay) và host trong
# components/ingress-traefik/ingress.yaml
kubectl apply -k deploy/k8s/overlays/k3s
# Không có Argo CD thì PreSync hook không chạy tự động. Job migrate vẫn được tạo cùng lúc với app.
# App sẽ lỗi cho tới khi schema có, nên chờ Job xong:
kubectl -n chat wait --for=condition=complete job/chat-migrate --timeout=5m
kubectl -n chat rollout status deploy/chat-gateway
kubectl -n chat get pods
```

Lần deploy sau với kubectl: xoá Job cũ (`kubectl -n chat delete job chat-migrate`) rồi apply lại, vì Job là bất biến.

Topic Kafka được relay tự tạo khi khởi động (`EnsureTopic`), hoặc tạo tay: `kubectl -n chat exec deploy/chat-relay -- /app/app kafka:topic`.

### Cách B: Argo CD (GitOps, khuyên dùng)

```bash
kubectl create namespace argocd
kubectl apply -n argocd --server-side -f https://raw.githubusercontent.com/argoproj/argo-cd/stable/manifests/install.yaml
kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d; echo
# Secret chat-secrets tạo như §6 (hoặc dùng Sealed Secrets trong Git)
kubectl apply -n argocd -f deploy/argocd/application.yaml
```

`application.yaml` theo dõi `deploy/k8s/overlays/k3s` trên nhánh `main`:
- `automated: {prune, selfHeal}`: Git là nguồn sự thật.
- `CreateNamespace`, `ServerSideApply`.
- `retry` với backoff.
- `ignoreDifferences` cho `/spec/replicas` của gateway, vì HPA quản lý con số này.
- Job `chat-migrate` là hook **PreSync** (`BeforeHookCreation`): mỗi lần sync, migration chạy xong mới tới các Deployment. Migration lỗi thì sync dừng lại và phiên bản cũ vẫn chạy.

Luồng phát hành: merge vào `main`, CI build `:<sha>`, cập nhật tag trong overlay (commit tay hoặc dùng Argo CD Image Updater), Argo CD sync: migrate rồi rolling update.

## 8. Autoscaling (HPA theo số kết nối)

`base/gateway.yaml` khai báo HPA với hai metric: `chat_ws_connections` (Pods, mục tiêu trung bình 25.000 mỗi pod) và CPU 65%. Metric thứ nhất cần **prometheus-adapter** chuyển gauge Prometheus thành Custom Metrics API:

```bash
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm install kps prometheus-community/kube-prometheus-stack -n monitoring --create-namespace \
  --set prometheus.prometheusSpec.podMonitorSelectorNilUsesHelmValues=false \
  --set prometheus.prometheusSpec.ruleSelectorNilUsesHelmValues=false
cat > adapter-values.yaml <<'EOF'
prometheus:
  url: http://kps-kube-prometheus-stack-prometheus.monitoring.svc
rules:
  custom:
    - seriesQuery: 'chat_ws_connections{namespace!="",pod!=""}'
      resources: { overrides: { namespace: { resource: namespace }, pod: { resource: pod } } }
      name: { as: chat_ws_connections }
      metricsQuery: 'sum(<<.Series>>{<<.LabelMatchers>>}) by (<<.GroupBy>>)'
EOF
helm install prometheus-adapter prometheus-community/prometheus-adapter -n monitoring -f adapter-values.yaml
kubectl get --raw "/apis/custom.metrics.k8s.io/v1beta1/namespaces/chat/pods/*/chat_ws_connections"
```

Bật component monitoring trong overlay (`components: - ../../components/monitoring`) để có PodMonitor và PrometheusRule. Overlay k3s mặc định **bỏ** metric kết nối và chỉ scale theo CPU, để chạy được khi chưa cài adapter.

Vì sao 25.000 mỗi pod: đo được ~48 KiB mỗi kết nối, nên 25k ≈ 1,2 GiB. Pod có limit 3 GiB còn dư cho burst và sync. Mục tiêu 100k kết nối tương ứng ≥ 4 pod.

## 9. Checklist lần deploy đầu

- [ ] `kubectl -n chat get pods`: mọi pod Running. Job `chat-migrate` Completed.
- [ ] `kubectl -n chat logs deploy/chat-relay`: có dòng `Relaying outbox to kafka`. Pod relay thứ hai im lặng (standby).
- [ ] `kubectl -n chat logs deploy/chat-fanout`: có `partitions assigned`, và các pod chia nhau 12 partition.
- [ ] `kubectl -n chat logs deploy/chat-gateway | grep 'gateway node started'`
- [ ] `curl https://chat.example.com/up` trả 200. `curl https://chat.example.com/metrics` trả **404**, nghĩa là metrics không lộ ra ngoài.
- [ ] Chạy `chatcli -server https://chat.example.com …` hai phiên, chat qua lại được.
- [ ] `kubectl -n chat rollout restart deploy/chat-gateway` trong lúc hai CLI đang chat: cả hai in `connected to gateway <pod mới>` và không mất tin.
- [ ] (staging) Chạy `/app/loadtest chaos` ở quy mô nhỏ từ một máy có `kubectl`, `-nodes https://chat.example.com`, `-kill-cmd 'kubectl -n chat delete pod <một pod gateway> --grace-period=0 --force'`. Kết quả phải là `LOST MESSAGES: 0`. Binary `loadtest` có sẵn trong image ở `/app/loadtest`.
- [ ] Cảnh báo `ChatNoGatewayConnections` firing khi scale gateway về 0 (thử ở staging).

## 10. Production: những gì khác so với k3s

| Thành phần | k3s overlay | Production |
|---|---|---|
| Postgres | StatefulSet 1 replica, PVC local-path | Managed (RDS/Cloud SQL/Neon), hoặc **CloudNativePG** 3 instance + backup WAL lên S3/R2. Nên có PgBouncer (transaction mode) |
| Valkey | Deployment 1 replica, không persistence | Managed Redis/Valkey có replica. Mất dữ liệu cũng chấp nhận được, vì route tự dựng lại |
| Redpanda | 1 broker, `dev-container`, RF=1 | 3 broker (Redpanda operator hoặc managed Kafka), `KAFKA_REPLICAS=3` |
| Ingress | Traefik | Cloudflare Tunnel (không mở cổng ra Internet) |
| Monitoring | tuỳ chọn | kube-prometheus-stack + prometheus-adapter + Alertmanager → PagerDuty/Slack |
| Secret | `kubectl create secret` | Sealed Secrets / External Secrets (Vault, AWS SM) |

`KAFKA_PARTITIONS` (12) chỉ có tác dụng khi **tạo** topic. Tăng partition về sau sẽ làm thay đổi ánh xạ conversation → partition, và có thể đảo thứ tự trong lúc chuyển. Client vẫn đúng nhờ seq (sẽ sync), nhưng hãy chọn đủ lớn ngay từ đầu.

## 11. NetworkPolicy

`base/networkpolicy.yaml`:
- `default-deny-ingress`: mọi pod trong `chat` đều từ chối kết nối vào.
- `allow-same-namespace`: các pod trong `chat` gọi nhau được (app tới Postgres/Valkey/Redpanda trong cluster, cloudflared tới gateway).
- `allow-gateway-http`: cổng 8000 của gateway nhận kết nối từ namespace `kube-system` (Traefik của k3s) và `ingress-nginx`.
- `allow-metrics-scrape`: cổng 9100 chỉ nhận từ namespace `monitoring`.

Khi dùng dịch vụ managed bên ngoài và muốn khoá cả egress, thêm policy `Egress` cho phép DNS (53), CIDR của DB/Valkey/Kafka, và `*.cloudflare.com:7844` cho cloudflared.

## 12. Vận hành thường ngày

```bash
kubectl -n chat get hpa chat-gateway                  # số pod và số kết nối trung bình
kubectl -n chat top pods
kubectl -n chat exec deploy/chat-gateway -- /app/app migrate:status
kubectl -n chat exec deploy/chat-relay -- /app/app outbox:prune --keep=1h
kubectl -n chat rollout undo deploy/chat-gateway       # rollback (Argo CD: revert commit)
```

Sự cố: xem [runbooks/](runbooks/README.md).
