# remotewm — Điều khiển Windows từ Mac

Hai chương trình viết bằng Go:

| Chương trình | Chạy trên | Nhiệm vụ |
|---|---|---|
| `agent.exe` | Windows | Chụp màn hình → nén JPEG → gửi đi; nhận chuột/phím → giả lập bằng `SendInput` |
| `viewer` | Mac | Mở cửa sổ hiện màn hình Windows, gửi chuột/phím sang |

Kết nối TCP đơn giản, dành cho dùng cá nhân trong mạng nhà. Mật khẩu là tuỳ chọn.

## Build (trên Mac)

```sh
make            # tạo dist/viewer (Mac) và dist/agent.exe (Windows x64, bản dev)
make agent-arm64  # nếu máy Windows dùng chip ARM
make test
```

## Chạy

**1. Trên Windows** — copy `dist/agent.exe` sang, mở PowerShell:

```powershell
.\agent.exe
```

Lần đầu Windows Firewall sẽ hỏi — chọn cho phép mạng *Private*. Agent in ra địa chỉ IP, ví dụ:

```
agent listening on :7070 (screen 1920x1080)
  connect from the Mac with: viewer -addr 192.168.1.20:7070
```

**2. Trên Mac** — cài app một lần:

```sh
make install    # tạo dist/RemoteWin.app và copy vào /Applications
```

Mở **RemoteWin** từ Launchpad/Applications. Lần đầu app hỏi IP máy Windows; kết nối thành công thì IP (và mật khẩu nếu có) được lưu ở `~/Library/Application Support/remotewm/viewer.json`, lần sau mở là tự kết nối.

- Đổi IP: bấm **⌘⇧A** trong cửa sổ app (dùng được cả khi đang mất kết nối).
- Sai mật khẩu: app tự hiện hộp thoại hỏi lại.
- Vẫn chạy được bằng dòng lệnh: `./dist/viewer -addr 192.168.1.20` (cờ `-addr`/`-password` ghi đè giá trị đã lưu).

Muốn có mật khẩu (nên đặt nếu hay dùng Wi-Fi chung) thì chạy agent với `-password "abc"` và viewer với `-password "abc"`. Không đặt thì ai cùng mạng cũng kết nối được.

## Tự khởi động cùng Windows

Đặt `agent.exe` vào chỗ cố định (vd `C:\Tools\remotewm\agent.exe`). Mở **PowerShell bằng "Run as administrator"** rồi chạy một lần:

```powershell
cd C:\Tools\remotewm
.\agent.exe -install
```

- Chạy bằng Admin: agent tạo task `remotewm-agent` trong Task Scheduler, tự chạy **với quyền Admin** mỗi lần bạn đăng nhập, tắt các bản agent cũ đang chạy rồi bật agent ngay.
- Chạy không có Admin: agent chỉ dùng mục Run trong registry, và **không điều khiển được cửa sổ của app chạy quyền Admin**. Khi một cửa sổ như vậy đang được chọn, Windows chặn toàn bộ chuột/phím từ agent. Viewer sẽ báo dòng `Bi chan: ...` trên màn hình.
- Cấu hình (kể cả `-password`, `-fps`, ...) lưu ở `%AppData%\remotewm\config.json`; log chạy ngầm ở `%AppData%\remotewm\agent.log`.

Gỡ bỏ (PowerShell Admin): `.\agent.exe -uninstall`.

> Agent chỉ chạy **sau khi đăng nhập**. Màn hình khoá/đăng nhập và hộp thoại UAC không điều khiển được; viewer sẽ báo khi gặp trường hợp này.

## Clipboard chung

Copy (⌘C) chữ hoặc hình trên Mac thì dán (Ctrl+V / ⌘V trong viewer) được trên Windows, và ngược lại.

- Hỗ trợ chữ (kể cả tiếng Việt) và hình ảnh; tối đa 4 MB chữ, 24 MB hình.
- Nội dung do trình quản lý mật khẩu (1Password, Bitwarden…) đánh dấu là bí mật **không** được gửi sang.
- Mỗi lần viewer kết nối, nội dung đang copy trên Mac được gửi sang Windows (nếu chưa gửi trước đó).
- Có độ trễ khoảng 1–2 giây sau khi copy. Copy **file** thì dùng ⌘⇧D (mục dưới), clipboard chỉ chứa chữ/hình.
- Tắt: chạy viewer với `-clipboard=false`.

## Tự động cập nhật

Mỗi lần push lên nhánh `main`, GitHub Actions (`.github/workflows/release.yml`) build `agent.exe` và tạo Release `v<số>`. Agent trên Windows cứ **10 phút** kiểm tra Release mới nhất một lần. Thấy bản mới thì nó tải về, kiểm tra SHA-256, thay file, **tự khởi động lại**. Viewer tự kết nối lại sau vài giây; không cần đăng nhập hay đụng vào máy Windows.

- Chỉ bản tải từ **Releases** mới tự cập nhật. Bản build tay (`make agent`) mang nhãn `dev` và không tự cập nhật.
- Xem phiên bản: `.\agent.exe -version`. Tắt tự cập nhật: thêm `-no-update`.
- Repo phải ở chế độ **Public** thì agent mới tải được Release mà không cần đăng nhập GitHub.
- Sửa file `.md` không tạo bản mới. Viewer (Mac) vẫn build tay bằng `make install`; nhớ build lại khi đổi giao thức.

**Cài lần đầu** (một lần duy nhất): tải `agent.exe` ở trang Releases của repo, đặt vào thư mục cố định, rồi chạy `.\agent.exe -install` trong PowerShell "Run as administrator".

## Copy file qua lại

| Chiều | Cách làm | File lưu ở |
|---|---|---|
| Mac → Windows | Kéo file/thư mục từ Finder **thả vào cửa sổ viewer** | `Downloads` trên Windows |
| Windows → Mac | Trong Explorer chọn file/thư mục, nhấn **⌘C** (thành Ctrl+C trên Windows), rồi nhấn **⌘⇧D** trong viewer | `~/Downloads` trên Mac (Finder tự mở và chỉ đúng file) |

- Thư mục được gửi kèm toàn bộ nội dung bên trong.
- Trùng tên thì file mới được đặt thành `ten (1).ext`, không ghi đè file cũ.
- Viewer hiện tiến độ (%) ở góc trên. Mất kết nối giữa chừng thì phần dở dang bị xoá; gửi lại từ đầu.
- Trong lúc gửi file lớn, hình có thể giật hơn vì dùng chung đường truyền; chuột/phím vẫn được ưu tiên.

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
- Dữ liệu không mã hoá: chỉ dùng trong mạng nhà. Dùng từ xa qua Internet thì đi qua VPN (vd Tailscale), **đừng mở port 7070 ra Internet**.
- Truyền ảnh bằng JPEG toàn khung: đủ dùng trong mạng LAN, chưa tối ưu cho Internet.
- Không có âm thanh.

## Cấu trúc mã

```
cmd/agent/              agent Windows (main.go), stub cho OS khác
cmd/viewer/             viewer (Ebiten): main.go, keymap.go, client_test.go
internal/proto/         giao thức đóng khung
internal/winhost/       chụp màn hình GDI + SendInput (chỉ build trên Windows)
```
