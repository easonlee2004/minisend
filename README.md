# MiniSend

MiniSend 是用 Go 编写的局域网文件传输工具。首版在 Windows 上通过命令行使用，支持 [LocalSend v2](https://github.com/localsend/protocol) 的 HTTPS 发现、注册和主动上传流程。与原版互传时，请启用加密并使用无需 PIN 的接收端。

## 在 Windows 上运行

需要 Go 1.26 或更高版本。在项目根目录打开 PowerShell。

```powershell
go build -trimpath -o .\bin\minisend.exe ./cmd/minisend
.\bin\minisend.exe --help
.\bin\minisend.exe discover -timeout 5s
```

### 接收

```powershell
.\bin\minisend.exe receive -name MiniSend-PC -dir "$HOME\Downloads\MiniSend"
```

如果本机原版 LocalSend 已占用 TCP 53317，给 MiniSend 指定另一个接收端口。

```powershell
.\bin\minisend.exe receive -port 53318 -name MiniSend-PC -dir "$HOME\Downloads\MiniSend"
```

收到请求后，核对对方 IP、文件数量和总大小。命令行最多预览前 10 个文件名，输入 `y` 或 `yes` 接收整批，直接回车拒绝。等待确认超时为两分钟。按 Ctrl+C 取消并退出监听。接收模式允许一个活动会话。

| 参数 | 目标路径已有文件时的行为 |
| --- | --- |
| `-conflict rename`（默认） | 保留原文件，依次尝试 `photo (1).jpg`、`photo (2).jpg` 等 |
| `-conflict skip` | 跳过同路径文件，不判断内容是否相同 |
| `-conflict overwrite` | 完整接收后才替换原文件。仅对可信来源使用 |

每个文件先写入同一目录中的随机 `.part` 文件。程序检查字节数，并在发送方提供 SHA-256 时验证摘要。取消或连接中断会清理未完成的文件，已经保存的文件保留。强制终止进程或断电可能留下临时文件。默认和跳过策略使用硬链接避免覆盖，建议选择 NTFS 目录。

### 发送

将下面的 IP 和文件路径换成实际值。选项放在文件参数前。指定非默认接收端口时，使用 `IP:端口`。

```powershell
.\bin\minisend.exe discover -to 192.168.1.100
.\bin\minisend.exe send -to 192.168.1.100 .\photo.jpg
.\bin\minisend.exe send -to 192.168.1.100 .\a.pdf .\b.txt
.\bin\minisend.exe send -to 192.168.1.100:53318 .\photos
```

文件夹按相对路径展开，包含顶层文件夹名，忽略空目录。发送端按顺序流式上传普通文件，不跟随符号链接。元数据上限为 16 MiB。传输过程显示整体进度、平均速度和预计剩余时间。

## 网络与身份

- 发现使用 IPv4 组播 `224.0.0.167:53317`，HTTPS 默认监听 TCP 53317。`-port` 修改本地 HTTPS 端口，组播端口保持不变。若组播不可用，可通过 `discover -to` 测试直连。直连失败时检查接收端是否正在监听、防火墙和无线网络客户端隔离。
- 设备名默认使用主机名。首次启动在用户配置目录的 `minisend/identity.pem` 中创建证书和私钥，Windows 默认位于 `%AppData%\minisend`。可通过 `-config` 指定独立目录。不要分享私钥。
- 仅在可信网络内使用。HTTPS 使用自签名证书，手动连接时固定本次操作首次连接的证书。首次连接未通过独立渠道验证身份，设备别名也不是身份凭据。
- 暂不支持 PIN、浏览器下载、文本消息、断点续传和后台服务。当前 Windows CLI 进程退出后停止监听。Android、Linux 的平台适配和图形界面尚未验收。

## 开发与验证

`core` 管理发现、HTTPS、会话、事件及传输。`platform` 提供桌面文件源、受限接收目录和设备身份。`cmd/minisend` 负责解析参数、确认请求和渲染进度。

```powershell
go test ./...
go vet ./...
# Windows 下竞态检测需要可用的 cgo 编译器
go test -race ./...
# 可选的 16 MiB 和 512 MiB 本机传输测试
$env:MINISEND_LARGE = "1"
go test -count=1 -run TestStreaming -v ./core
Remove-Item Env:MINISEND_LARGE
```

已在同一台 Windows 电脑上使用 LocalSend 1.19.1（协议 v2.2）验证发现、直接查询、单文件双向传输和 SHA-256 一致性。多文件、嵌套目录、空文件、重名策略、拒收、非法路径、错误令牌、校验失败、取消、连接中断和大文件使用 MiniSend 本机回环测试。跨设备和手机端互通仍需实测。
