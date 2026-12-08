# Testing

| Tầng | Ở đâu | Chạy | Cần gì |
|---|---|---|---|
| Unit | `tokens/tokens_test.go` | `go test ./tokens` | — |
| Thuộc tính (property) | `chatclient/session_test.go` | `go test ./chatclient` | — |
| Feature (HTTP) | `tests/feature/*_test.go` | `go test ./tests/feature` | Postgres (`make up`) |
| End-to-end | `tests/e2e/e2e_test.go` (build tag `e2e`) | `make e2e` | Stack đang chạy (`make stack`) |
| Load / chaos | `cmd/loadtest` | `make loadtest-* / chaos-gateway` | `make stack-load` |

`make test` chạy toàn bộ trừ e2e, có `-race`. `make lint` chạy gofmt và `go vet`, kể cả phần build tag e2e.

## Feature test (Laravel for Go `laraveltest`)

- `tests.New(t)` dựng app thật. `RefreshDatabase` tạo DB copy `chat_test_N` cho mỗi package, và **mỗi test chạy trong một transaction rồi rollback**, nên các test độc lập với nhau và chạy nhanh.
- Xác thực: `client.WithToken(access)`, hoặc `ActingAs(user)`.
- Các test chính:
  - `TestSendingGivesMessagesConsecutiveSeqs`: seq 1, 2, 3… liên tục.
  - `TestAReplayedClientMsgIDStoresOneMessage`: gửi lại trả **200** và đúng tin gốc.
  - `TestTheSameClientMsgIDFromAnotherSenderIsAnotherMessage`: unique theo người gửi.
  - `TestClientsSyncAfterASeq`, `TestSyncReturnsOnlyConversationsWithNewMessages`
  - `TestReceiptWatermarksOnlyMoveForward`
  - `TestAdminsAddMembersWhoSeeHistoryFromTheirJoin`: `joined_seq`.
  - `TestRefreshTokensRotateAndRevokeEverythingWhenReused`

Lưu ý khi viết test: mọi việc đều nằm trong transaction của test, nên `db.Outside(...)` (chạy ngoài transaction) **không thấy** dữ liệu của test. Đây là lý do `tokens.Rotate` thu hồi token bên trong transaction rồi mới trả lỗi sau khi commit.

## Test thuộc tính của client

`TestDeliveryIsInOrderAndExactlyOnce` dùng `testing/quick`, 500 ca ngẫu nhiên. Mỗi ca sinh một luồng frame `message`/`sent` có trùng lặp, đảo thứ tự và thiếu tin, rồi bổ sung bằng một lần sync. Test khẳng định dãy tin `Delivered` mà client phát ra luôn là `1, 2, …, n`: không trùng, không thiếu, không đảo.

## E2E (2 node thật)

`CHAT_E2E_NODES=http://127.0.0.1:8100,http://127.0.0.1:8101`:

| Test | Kiểm chứng |
|---|---|
| `TestMessagesCrossGatewayNodesInOrder` | Người gửi ở node A, người nhận ở node B, 50 tin đúng thứ tự |
| `TestReplayedClientMsgIDIsStoredOnce` | Gửi lại qua WebSocket, `duplicate: true`, chỉ có một tin |
| `TestConcurrentSendersGetDenseSequence` | Nhiều người gửi cùng lúc vào một nhóm, seq liên tục từ 1..N |
| `TestReconnectingClientSyncsWhatItMissed` | Client ngắt kết nối, người khác gửi tiếp, client kết nối lại và nhận đủ |
| `TestOfflineMemberGetsOneCoalescedNotification` | Gửi nhiều tin tới người offline, chỉ sinh **1** push notification |

## Load và chaos

Xem [performance.md](performance.md). `chaos` thoát với mã lỗi nếu có tin đã nhận `sent` mà không tới người nhận. CI chạy nó ở quy mô nhỏ (`USERS=400`).

## CI (`.github/workflows/ci.yml`)

1. **lint**: gofmt, `go vet`, `govulncheck`.
2. **test**: service Postgres, `go test -race ./...`.
3. **e2e**: `make stack` (compose + devstack), `make e2e`, `make chaos-gateway USERS=400`. Khi lỗi thì in log devstack.
4. **image**: `make k8s-validate` (kustomize + kubeconform), build image. Trên `main` thì push `ghcr.io/<repo>:<sha>` và `:latest`.
