# Đưa chat-go ra Internet qua Cloudflare

Hai cách. Chọn **A** nếu có thể.

| | A. Cloudflare Tunnel | B. DNS proxy (đám mây cam) tới IP công khai |
|---|---|---|
| Cổng mở trên server | **Không có**: cloudflared tự dial ra ngoài | 80/443 (Traefik hoặc LoadBalancer) |
| Cần IP tĩnh | Không | Có |
| TLS tới origin | Có sẵn trong tunnel | Cần chứng chỉ origin (Cloudflare Origin CA hoặc Let's Encrypt) |
| Manifest | `components/cloudflared` | `components/ingress-traefik` |
| Hợp với | Homelab, k3s sau NAT, production | Khi đã có load balancer |

Cả hai đều hỗ trợ **WebSocket** trên mọi gói Cloudflare, kể cả Free, mà không cần cấu hình thêm.

## A. Cloudflare Tunnel

### 1. Tạo tunnel (remotely-managed)

1. Cloudflare dashboard → **Zero Trust** → **Networks** → **Tunnels** → *Create a tunnel* → loại **Cloudflared**. Đặt tên, ví dụ `chat-k3s`.
2. Ở bước cài connector, **chỉ copy token** (chuỗi dài sau `--token`). Không cần chạy lệnh cài.
3. Tab **Public Hostname** → *Add*:
   - Subdomain `chat`, domain `example.com`
   - Service: `HTTP` → `chat-gateway.chat.svc.cluster.local:80`
   - Để nguyên *HTTP Host Header*. cloudflared chuyển tiếp Host gốc (`chat.example.com`), và giá trị này phải khớp host của `APP_URL`, vì ở `APP_ENV=production` TrustHosts của Laravel trả 400 cho host khác. Chỉ đặt giá trị khi origin cần một host khác.

Cloudflare tự tạo bản ghi DNS `chat.example.com` (CNAME tới `<tunnel-id>.cfargotunnel.com`, proxied).

### 2. Deploy cloudflared

```bash
kubectl -n chat create secret generic cloudflared --from-literal=TUNNEL_TOKEN='<token>'
```

Bật component trong overlay. `overlays/production` đã có sẵn. Với k3s, bỏ comment dòng sau trong `overlays/k3s/kustomization.yaml`:

```yaml
components:
  - ../../components/ingress-traefik   # có thể bỏ nếu chỉ dùng tunnel
  - ../../components/cloudflared
```

`kubectl apply -k deploy/k8s/overlays/k3s` (hoặc để Argo CD sync).

Component gồm 2 replica `cloudflare/cloudflared` (mỗi replica mở 4 kết nối tới 2 datacenter Cloudflare), chạy nonroot với root FS chỉ đọc, có `livenessProbe /ready` trên cổng metrics 2000, và một NetworkPolicy cho phép cloudflared gọi tới gateway:8000.

Kiểm tra:

```bash
kubectl -n chat logs deploy/cloudflared | grep -i 'registered tunnel connection'
curl -sI https://chat.example.com/up            # 200, header "server: cloudflare"
```

### 3. Cân bằng tải và drain

cloudflared gọi tới **Service** `chat-gateway`, nên kube-proxy chia *mỗi kết nối TCP mới* sang một pod. Một WebSocket nằm cố định trên một pod suốt đời của nó, đúng như mong muốn. Khi một pod drain, các kết nối mở lại sẽ tới pod khác vì endpoint của pod cũ đã bị gỡ (nhờ `preStop sleep 3`).

## B. DNS proxy tới Traefik

1. DNS: bản ghi `A chat.example.com → <IP công khai của node k3s>`, **Proxied** (đám mây cam).
2. **SSL/TLS → Overview → Full (strict)**.
3. Chứng chỉ origin: SSL/TLS → Origin Server → *Create certificate* (hiệu lực 15 năm), rồi:
   ```bash
   kubectl -n chat create secret tls chat-tls --cert=origin.pem --key=origin-key.pem
   ```
   Bỏ comment phần `tls:` trong `components/ingress-traefik/ingress.yaml`.
4. Chỉ cho phép IP của Cloudflare vào cổng 443 (firewall của máy chủ hoặc security group). Danh sách: https://www.cloudflare.com/ips/
5. Cho Traefik tin header của Cloudflare để IP thật của client đi tiếp vào app:
   ```yaml
   # /var/lib/rancher/k3s/server/manifests/traefik-config.yaml
   apiVersion: helm.cattle.io/v1
   kind: HelmChartConfig
   metadata: { name: traefik, namespace: kube-system }
   spec:
     valuesContent: |-
       ports:
         websecure:
           forwardedHeaders:
             trustedIPs: [173.245.48.0/20, 103.21.244.0/22, 103.22.200.0/22, 103.31.4.0/22, 141.101.64.0/18,
                          108.162.192.0/18, 190.93.240.0/20, 188.114.96.0/20, 197.234.240.0/22, 198.41.128.0/17,
                          162.158.0.0/15, 104.16.0.0/13, 104.24.0.0/14, 172.64.0.0/13, 131.0.72.0/22]
   ```

## Cấu hình ứng dụng phía sau Cloudflare

| Biến | Giá trị | Vì sao |
|---|---|---|
| `APP_URL` | `https://chat.example.com` | TrustHosts và URL tuyệt đối |
| `WS_ALLOWED_ORIGINS` | `chat.example.com` (thêm domain web app nếu khác) | Kiểm tra Origin khi upgrade WebSocket |
| `TRUSTED_PROXIES` | CIDR pod của cluster (k3s: `10.42.0.0/16`) | Request tới app đi qua cloudflared hoặc Traefik trong cluster. Tin `X-Forwarded-For` từ các pod này để throttle theo **IP thật** |
| `WS_DRAIN_WINDOW` | `10s` | |

> Với cách B, nếu muốn app tự kiểm tra IP Cloudflare (thay vì để Traefik làm), liệt kê cả dải IP của Cloudflare lẫn dải pod trong `TRUSTED_PROXIES`. Laravel bỏ qua mọi proxy tin cậy và lấy địa chỉ đầu tiên không tin cậy làm IP client. **Không** dùng `*` khi có nhiều tầng proxy (xem docs `middleware.md#trusting-proxies` của Laravel for Go).

## Timeout và giới hạn của Cloudflare với WebSocket

| Giới hạn | Giá trị | Ảnh hưởng tới chat-go |
|---|---|---|
| Idle timeout của kết nối proxied | ~100 s không có dữ liệu | Server gửi **ping mỗi 30 s** (`PingInterval`), nên kết nối không bao giờ bị coi là rảnh |
| Cloudflare khởi động lại edge / triển khai phần mềm | Thỉnh thoảng đóng WebSocket | Client reconnect + sync, không mất tin. Đây là lý do backoff phải có jitter |
| Kích thước message WebSocket | Cloudflare không giới hạn chặt | App giới hạn frame client ≤ 64 KiB, body ≤ 4.000 byte |
| Body HTTP | 100 MB (Free/Pro) | Không liên quan (tạo nhóm 10.000 người ≈ 100 KB) |
| Số kết nối đồng thời | Không có giới hạn công bố cho WebSocket | Theo dõi `chat_ws_connections` |

## Bảo mật ở edge

1. **WAF → Custom rules**: chặn mọi request tới `/metrics`, phòng trường hợp cấu hình sai (`http.request.uri.path eq "/metrics"` → Block).
2. **Rate limiting rules** (tầng đầu tiên, trước khi tới app):
   - `/api/auth/*`: 30 req / 1 phút / IP → Block 10 phút.
   - `/ws`: 60 lần upgrade / 1 phút / IP. Chặn vòng reconnect sai (client lỗi không có backoff).
   - App vẫn giữ throttle riêng (`AUTH_THROTTLE_PER_MINUTE`, 600 tin/phút, token bucket WebSocket) như lớp thứ hai.
3. **Không bật "Under Attack Mode"** hay JS challenge cho `/api/*` và `/ws`, vì client không phải trình duyệt sẽ không qua được challenge. Nếu cần, chỉ bật cho trang web, và dùng *Skip* rule cho `/api` và `/ws`.
4. **Token trong query string** (`/ws?token=`): access token chỉ sống 15 phút. Ngoài ra, nếu dùng **Logpush**, hãy bỏ trường `ClientRequestURI` hoặc dùng *Log redaction* để không lưu token. cloudflared không log query theo mặc định.
5. **Bot Fight Mode** có thể chặn client CLI hoặc mobile. Nếu bật, thêm Skip rule cho `/api` và `/ws`.
6. (Tuỳ chọn) **Cloudflare Access** đặt trước Grafana hoặc Argo CD bằng một public hostname khác trên cùng tunnel. Ví dụ `argocd.example.com` → `https://argocd-server.argocd.svc` (No TLS Verify) với policy email.

## Kiểm tra end-to-end qua Cloudflare

```bash
curl -s https://chat.example.com/up -o /dev/null -w '%{http_code}\n'        # 200
curl -s https://chat.example.com/metrics -o /dev/null -w '%{http_code}\n'   # 404 (hoặc 403 nếu có WAF rule)
bin/chatcli -server https://chat.example.com -profile ada register "Ada" ada@example.com secret123
bin/chatcli -server https://chat.example.com -profile ada chat <id>         # "· connected to gateway chat-gateway-…"
# Khi chạy loadtest qua Cloudflare, nhớ rằng rate limit ở edge sẽ chặn trước. Chạy loadtest trong cluster thì hơn.
```
