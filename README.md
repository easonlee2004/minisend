# MiniSend

MiniSend 是用 Go 编写的局域网文件传输工具。Windows 提供桌面预览版与命令行版，支持 [LocalSend v2](https://github.com/localsend/protocol) 的 HTTPS 发现、注册和主动上传流程。与原版互传时，请启用加密并使用无需 PIN 的接收端。

## 项目结构

项目图标位于 `app/assets/img/`。Windows 使用 `app/windows/icon.rc` 生成的 `icon_windows_amd64.syso` 嵌入程序图标，并使用 `app/windows/icon.png` 显示托盘图标。更新图标时，在 `app/windows/` 执行 `windres -i icon.rc -o icon_windows_amd64.syso -O coff`，同步更新 Android 的启动器资源。

平台工程按 [LocalSend 的 app 目录](https://github.com/localsend/localsend/tree/main/app) 并列组织。Windows 与 Android 使用各自的界面框架，共享 Go 传输实现。

| 目录 | 职责 |
| --- | --- |
| [app/windows](app/windows/) | Wails 入口、桌面控制器 `internal/desktop/`、Vue 前端 `ui/` 和 Windows 构建脚本 |
| [app/android](app/android/README.md) | Android Studio 工程、Compose 客户端 `app/` 和 gomobile 桥接 `mobile/` |
| [cli](cli/) | 独立命令行入口、请求确认和进度输出 |
| [packages/core](packages/core/) | 设备发现、HTTPS、会话、事件和文件传输 |
| [packages/core/tests](packages/core/tests/) | 核心传输测试和 Windows 性能基准脚本 |
| [packages/platform](packages/platform/) | 文件源、接收目录、平台文件写入和设备身份 |

以下命令均从仓库根目录执行。使用 Android Studio 时打开 `app/android/`，首次构建前按 [Android 构建说明](app/android/README.md#构建) 生成 AAR。

## Windows 桌面预览版

发布包中的 `MiniSend.exe` 可直接启动，需要 Windows WebView2 运行时。桌面端使用 Wails v3、Vue 3 和 TypeScript。CLI 可独立使用。两个程序共享默认设备身份，同时测试两个实例时请使用独立配置与不同监听端口。

- **设备**　通过文件或文件夹选择器、拖放、资源管理器复制后按 Ctrl+V 添加。拖到设备只预选目标。点击文件夹可进入子目录，确认发送时会发送整份清单。点击 × 立即移除该文件或整个文件夹，原文件保留，需要时可重新添加。目标离线后保留清单，恢复后需要重新确认。
- **接收**　默认弹窗与系统通知同时提醒。取消勾选可以排除文件，本次保存目录和重名策略不改变全局配置。若通知未显示，可在「传输 → 进行中」打开待处理请求。
- **传输**　支持同时一发一收。历史只保存方向、设备名、结束时间、文件数、大小和结果。清空历史不会删除磁盘文件。
- **设置**　名称、目录和端口需要点击应用。传输期间请在任务结束后再应用名称或端口。关闭默认隐藏到托盘，连续隐藏 5 分钟后释放主窗口。托盘可恢复、打开接收目录或退出。同一配置下重复启动会唤回已有窗口。

默认目录为 `%USERPROFILE%\\Downloads\\MiniSend`，设置与摘要保存在 `%APPDATA%\\minisend` 下的 `settings.json` 与 `history.json`。环境变量 `MINISEND_CONFIG` 可以指定单独的桌面配置目录。未保存设置且默认端口无法监听时，桌面端会提示实际分配的端口。手动配置过的端口不会自动改写。

### 从源码构建

在 Windows 上从仓库根目录执行下列命令。验证环境为 Go 1.27、Node.js 24、pnpm 11 和 WebView2。脚本安装锁定依赖，运行前端测试、类型检查、Go 测试及静态检查，再编译两个程序。直接运行 Go 构建之前要先生成前端资源。

```powershell
.\\build-windows.ps1
.\\dist\\MiniSend.exe
```

### 桌面验证范围

本机 GUI 与 MiniSend CLI 双向传输了 27 字节测试文件，校验 SHA-256 一致。检查了真实窗口导航时的尺寸、接收弹窗、文件选择、设备发现和历史摘要。发布版验证了启动、WebView2 加载、发现查询与二次启动。自动化测试覆盖双向任务、独立取消、选收、目录隔离、端口回滚、指纹变化、摘要持久化和组件交互。

若本机原版 LocalSend 正在使用 53317，可执行只查询设备信息及核对证书的测试。此项不发送文件。

```powershell
$env:MINISEND_CHECK_LOCALSEND = "1"
go test -count=1 -run TestLocalSendIdentity ./app/windows/internal/desktop
Remove-Item Env:MINISEND_CHECK_LOCALSEND
```

桌面端与原版的双向文件传输、跨机测试、多档 DPI、拖放与粘贴、系统通知激活、托盘释放恢复和性能仍需专项验收。目前仅为不超过 4 MiB 的 PNG、JPEG、WebP 提供图片预览，视频使用类型图标。CLI 既有互通记录见下文。

## 在 Windows 上运行命令行版

需要 Go 1.26 或更高版本。在项目根目录打开 PowerShell。

```powershell
go build -trimpath -o .\bin\minisend.exe ./cli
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

[Go 批量传输与性能验证](docs/core-transfer.md) 介绍统一接口、并发上限、逐文件结果、重发规则和本机基准复现方法。

根模块包含 Windows 客户端、CLI 与共享包。Android 桥接使用独立的 Go 模块，需要单独测试。

```powershell
go test ./...
go vet ./...
Push-Location app/android/mobile
go test ./...
go vet ./...
Pop-Location
# Windows 下竞态检测需要可用的 cgo 编译器
go test -race ./...
# 可选的 16 MiB 和 512 MiB 本机传输测试
$env:MINISEND_LARGE = "1"
go test -count=1 -run TestStreaming -v ./packages/core/tests
Remove-Item Env:MINISEND_LARGE
```

命令行版已在同一台 Windows 电脑上使用 LocalSend 1.19.1（协议 v2.2）验证发现、直接查询、单文件双向传输和 SHA-256 一致性。多文件、嵌套目录、空文件、重名策略、拒收、非法路径、错误令牌、校验失败、取消、连接中断和大文件使用 MiniSend 本机回环测试。跨设备和手机端互通仍需实测。
