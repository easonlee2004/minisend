# MiniSend Android 技术验证版

沿用 Android Studio 工程，最低 API 28，编译和目标 API 37。Compose 联调页提供单文件选择、IPv4 直连、组播发现、接收确认、进度与独立取消。测试时请在可信局域网中保持页面打开。此阶段没有常驻服务或正式 UI。

## 构建

验证环境为 Windows、Go 1.27.5、Android Studio JBR 25、NDK r28c（28.2.13676358）、SDK Platform 37 和 Build Tools 36.0.0。使用 Android Studio SDK Manager 安装对应组件。确保 go 和 adb 在 PATH 中。在仓库根目录使用 PowerShell，按本机安装位置调整环境变量。

```powershell
$env:JAVA_HOME = 'E:\Dev\Android Studio\jbr'
$env:ANDROID_HOME = "$env:LOCALAPPDATA\Android\Sdk"
./android/build-core.ps1
Set-Location android
./gradlew.bat :app:assembleDebug :app:assembleDebugAndroidTest :app:testDebugUnitTest :app:lintDebug
Set-Location ..
```

首次打开工程前以及 Go 源码发生变化后需要运行 build-core.ps1。独立模块 mobile/go.mod 锁定 gomobile 和 gobind 到 v0.0.0-20261210021432-8278c22f72ca。生成的 app/libs/minisend.aar 包含 arm64-v8a、x86_64。AAR、源码包、本机配置及 APK 均不入库。调试包位于 android/app/build/outputs/apk/debug/app-debug.apk。

## 桥接与存储

- Kotlin 通过 mobile.Mobile.start 启动 Go HTTPS 服务，使用任务 ID 处理 JSON 回调、确认和取消。回调只向主线程队列投递事件。文件内容不经 JSON 或 JNI 传输。
- Android 负责申请局域网权限、持有组播锁和枚举网卡，Go 复用 core 的发现与传输协议。模拟器限制 Go 直接枚举 netlink 网卡。
- 系统文件选择器返回的 URI 按 64 KiB 分块暂存到私有缓存，发送结束后清理。需要额外的文件大小等量空间。收件保存在应用私有 no_backup/incoming，重名自动改名。Android 通过 renameat2 的 RENAME_NOREPLACE 发布完整文件，避免沙箱拒绝硬链接。正式版公共 Download/MiniSend 目录、后台通知、多选及文件夹交互留待后续。
- 传输测试仅使用生成数据。Windows Go 对端只监听回环地址，Android 测试服务监听 53831，组播另用 53833。自动测试使用独立临时目录。

## 模拟器复测

在根目录执行。仅对专用模拟器使用 install -g，真机使用正常权限提示。确认端口 53831 和 53832 没有已有映射。

```powershell
adb devices
$serial = 'emulator-5554'
adb -s $serial install -r -g android/app/build/outputs/apk/debug/app-debug.apk
adb -s $serial install -r android/app/build/outputs/apk/androidTest/debug/app-debug-androidTest.apk
$pkg = 'com.github.easonlee.minisend'
adb -s $serial shell am instrument -w -e class "$pkg.BridgeTest" "$pkg.test/androidx.test.runner.AndroidJUnitRunner"
go test ./...
Push-Location mobile
$env:MINISEND_EMULATOR = $serial
go test -count=1 -v ./...
Pop-Location
```

直接运行仪器测试时，Windows 用例会跳过。mobile 中的 Go 测试负责建立和释放 ADB 正反向端口映射，单独触发 Windows 用例。未设置 MINISEND_EMULATOR 时跳过该联调测试。

| 检查 | 本次结果 |
| --- | --- |
| API 37 x86_64 模拟器，16 KiB 内存页 | 首次创建身份、冷启动、加载 libgojni、Windows CLI 直连读取 v2.2 信息通过 |
| 组播 | 同一模拟器内两个不同身份的 Go 节点发现通过，真机结果见下文 |
| Android → Windows Go 核心 → Android | 经 ADB 回环转发连续三轮通过，双向进度回调、大小和 SHA-256 一致 |
| 拒绝、发送中取消、接收中取消 | 模拟器回环测试通过，收件目录无残留 |
| APK 和静态检查 | 两种 ABI 的 APK 16 KiB 对齐通过。Go 测试、go vet、Gradle 单测通过。Lint 0 错误、16 警告，含依赖版本、模板资源和生命周期库部分 lint 检查被跳过 |

往返样本为 1,048,576 字节，按 0 到 255 循环。SHA-256 为 `fbbab289f7f94b25736c58be46a994c441fd02552cc6022352e3d86d2fab7c83`。

## 真机验收记录

2026-12-27，V2352GA，Android 16，arm64-v8a，4 KiB 内存页。手机使用 Wi-Fi，Windows 使用同一局域网内的有线以太网。ADB 仅用于安装、操作、预置和检查样本，未使用端口转发。Windows 原版 LocalSend 占用 53317，MiniSend CLI 接收端使用 53836。Android 监听 53317。

| 项目 | 实测结果 |
| --- | --- |
| IP 直连与自动发现 | 两端均通过直接地址和发现结果完成发送。手机使用系统选择器选择测试文件，Windows 使用 CLI。发现后从 Windows 发送时使用 discover 返回的地址 |
| 内容校验 | 随机样本 ms-real-27.bin 共 1,048,576 字节，两端 SHA-256 均为 `82e60d592f80d81ec2bdc50c2d5b760dfc40d011fc89578f1c29cc5788505cf2`。两端再次接收均自动重命名为 ms-real-27 (1).bin，内容一致 |
| 拒收与取消 | 手机拒收时返回 403。接收 256 MiB 文件时观察到 60,702,720 字节的 .part，手机取消后该文件清除，之前完成的文件校验通过。Windows CLI 将远端取消显示为 409 peer busy，提示有待细化 |
| 地址输入 | 真机中文输入法全角冒号触发端口输入异常。改用 ASCII 键盘提示，发送时统一转换标点。手输含端口地址复测通过 |
| 启动顺序 | 真机先启动时单次公告偶有漏发现。共享核心增加启动后 650 ms 和 1,800 ms 两次重试。更新 Windows CLI 后连续 6 轮各 4 秒的发现测试均找到手机，其中最后 3 轮手机也已更新。已发布的 Windows 包未更新 |

本次通过前台技术验证。测试结束已清理手机样本。联调页仍会保留离线设备，正式版需要设备过期、发送前在线检查和离线后重新确认。原版 LocalSend 和第二台 Android 的完整矩阵仍待测。

## 真机复测

ARM64 真机与 Windows 使用同一局域网，关闭测试端口映射，保持两端 MiniSend 在前台。使用调试 APK，允许局域网权限。若默认端口被占用，使用 CLI 的 -port 指定空闲端口，并在手机直连时填写 IPv4:端口。

1. 在 Windows 生成一个已知内容的 probe.bin，用 Get-FileHash -Algorithm SHA256 记录摘要，记录长度。通过 adb push 将样本放入手机 Download 供选择。
2. 先用 IP 直连，手机选择 probe.bin 发送到 Windows，Windows 确认接收。再从 Windows 将样本发回手机，手机确认接收。检查双方进度、长度和摘要。调试包可用以下命令查看私有目录，重名时按实际文件名调整。
3. 分别拒绝请求和中途取消大文件，检查此前已完成的文件仍在，未完成文件和 .part 均已清理。
4. 独立重启两端，验证无需手输 IP 即能互相发现、选中并收发。记录机型、系统、网络和结果。通过后进入正式 UI 设计。首版最终互通矩阵仍包括 Windows MiniSend、Windows LocalSend、另一台 Android MiniSend 和 Android LocalSend 共四组对端、八个方向。

```powershell
adb -s $phone shell run-as com.github.easonlee.minisend ls -la no_backup/incoming
adb -s $phone shell run-as com.github.easonlee.minisend sha256sum no_backup/incoming/probe.bin
```
