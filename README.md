# remotewm — Điều khiển Windows từ Mac

Hai chương trình viết bằng Go:

| Chương trình | Chạy trên | Nhiệm vụ |
|---|---|---|
| `agent.exe` | Windows | Chụp màn hình → nén JPEG → gửi đi; nhận chuột/phím → giả lập bằng `SendInput` |
| `viewer` | Mac | Mở cửa sổ hiện màn hình Windows, gửi chuột/phím sang |

Kết nối qua TCP có mã hoá TLS 1.3, xác thực bằng mật khẩu (HMAC challenge, mật khẩu không truyền qua mạng).

## Build (trên Mac)

```sh
make            # tạo dist/viewer (Mac) và dist/agent.exe (Windows x64)
make agent-arm64  # nếu máy Windows dùng chip ARM
make test
```

## Chạy

**1. Trên Windows** — copy `dist/agent.exe` sang, mở PowerShell:

```powershell
.\agent.exe -password "mat-khau-cua-ban"
```

Lần đầu Windows Firewall sẽ hỏi — chọn cho phép mạng *Private*. Agent in ra địa chỉ IP và **fingerprint** của chứng chỉ, ví dụ:

```
agent listening on :7070 (screen 1920x1080)
certificate fingerprint: 3F2A:91C0:...
  connect from the Mac with: viewer -addr 192.168.1.20:7070
```

**2. Trên Mac:**

```sh
./dist/viewer -addr 192.168.1.20:7070 -password "mat-khau-cua-ban" -fingerprint "3F2A:91C0:..."
```

`-fingerprint` không bắt buộc nhưng nên dùng: nó đảm bảo bạn đang nói chuyện đúng với máy Windows của mình (chống MITM). Fingerprint được lưu cố định tại `%AppData%\remotewm\agent.pem` nên không đổi giữa các lần chạy.

Có thể đặt biến môi trường `REMOTEWM_PASSWORD` / `REMOTEWM_FINGERPRINT` thay cho tham số.

## Tự khởi động cùng Windows

Đặt `agent.exe` vào chỗ cố định (vd `C:\Tools\remotewm\agent.exe`), rồi chạy **một lần**:

```powershell
.\agent.exe -install -password "mat-khau-cua-ban"
```

Lệnh này:
- lưu cấu hình vào `%AppData%\remotewm\config.json`, mật khẩu được mã hoá bằng DPAPI nên chỉ user Windows này đọc được;
- thêm agent vào mục `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, để mỗi lần bạn **đăng nhập** Windows agent tự chạy ngầm (`-background`, không có cửa sổ);
- chạy agent luôn và in fingerprint/IP như bình thường.

Khi chạy ngầm, log ghi vào `%AppData%\remotewm\agent.log`. Các cờ `-fps`, `-quality`, `-scale`, `-listen` truyền kèm `-install` cũng được lưu lại. Muốn đổi thì chạy `-install` lần nữa với giá trị mới.

Gỡ tự khởi động: `.\agent.exe -uninstall` (agent đang chạy thì kết thúc trong Task Manager).

> Agent chỉ chạy **sau khi đăng nhập**, không chạy ở màn hình đăng nhập. Muốn điều khiển cả lúc chưa đăng nhập thì phải viết thành Windows service, phức tạp hơn nhiều. Nên bật tự đăng nhập Windows nếu cần.

## Tuỳ chọn agent

| Cờ | Mặc định | Ý nghĩa |
|---|---|---|
| `-listen` | `:7070` | Cổng lắng nghe |
| `-fps` | `20` | Số khung hình tối đa/giây |
| `-quality` | `70` | Chất lượng JPEG (1–100) |
| `-scale` | `1.0` | Thu nhỏ hình gửi đi, vd `0.5` cho màn 4K hoặc mạng chậm |

## Bàn phím

Mặc định (`-mac-keys=true`) phím được đổi cho quen tay người dùng Mac:

| Trên Mac | Gửi sang Windows |
|---|---|
| ⌘ Cmd | Ctrl (⌘C / ⌘V / ⌘Z hoạt động như trên Mac) |
| ⌃ Ctrl | Phím Windows |
| ⌥ Option | Alt |

Dùng `-mac-keys=false` để gửi đúng phím vật lý (Cmd → Win, Ctrl → Ctrl).

## Giới hạn hiện tại

- Chỉ màn hình chính (primary monitor) của Windows.
- macOS giữ lại một số tổ hợp phím hệ thống (⌘Tab, ⌘Space, ⌘Q đóng viewer) — chúng không sang được Windows.
- Agent chạy quyền thường thì không điều khiển được cửa sổ chạy quyền Admin và màn hình UAC/khoá máy. Chạy `agent.exe` bằng "Run as administrator" nếu cần điều khiển app Admin (màn hình UAC/khoá máy vẫn không được — cần cài thành Windows service).
- Truyền ảnh bằng JPEG toàn khung: đủ dùng trong mạng LAN, chưa tối ưu cho Internet. Dùng qua Internet thì nên đi qua VPN (vd Tailscale) thay vì mở port ra ngoài.
- Không có âm thanh, clipboard, truyền file.

## Cấu trúc mã

```
cmd/agent/              agent Windows (main.go), stub cho OS khác
cmd/viewer/             viewer (Ebiten): main.go, keymap.go, client_test.go
internal/proto/         giao thức đóng khung + TLS/fingerprint
internal/winhost/       chụp màn hình GDI + SendInput (chỉ build trên Windows)
```
