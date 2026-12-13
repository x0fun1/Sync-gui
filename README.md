# Rclone Sync

轻量的 Windows 和 macOS 双向文件夹同步工具。桌面界面使用 Go、Wails 和系统 WebView，文件传输与云端授权交给 Rclone。

[下载发布包](https://github.com/x0fun1/Sync-gui/releases) · [构建记录](https://github.com/x0fun1/Sync-gui/actions/workflows/release.yml) · [代码结构与运行机制](docs/architecture.md)

## 开始使用

1. Windows x64 可选择安装器或解压便携 ZIP。macOS Intel 和 Apple Silicon 共用一个 Universal 包，可从 DMG 拖入「应用程序」，或解压便携 ZIP。
2. 如果网络需要代理，先打开 **设置 → 网络代理**，选择模式，测试并保存。没有安装 Rclone 也能设置网络、并发和保存任务草稿。
3. 打开 **设置 → Rclone**。可以选择「下载并安装」或选择已有的 `rclone.exe` / `rclone`。应用内安装会从 [Rclone 官方下载站](https://downloads.rclone.org/v1.76.1/) 下载固定版本，用程序内置的 [SHA-256](https://downloads.rclone.org/v1.76.1/SHA256SUMS) 校验压缩包，只提取对应平台的程序。不会修改全局 PATH 或覆盖系统安装。
4. 选择「添加连接」，填写名称、选择服务商，按向导回答 Rclone 的问题。如需授权，在系统浏览器完成登录。已有配置时也可以选择受信任的 `rclone.conf` 并保存。向导取消或超时后不会将临时配置写回原文件。
5. 在 **存储连接** 测试连接，再到 **同步任务** 选择本地目录与远端目录。第一次请使用已有备份的测试目录，检查远端根目录和存储桶路径。勾选双向删除确认后才会启用。
6. 在 **传输队列** 可单独上传或下载文件。手动传输要求目标文件不存在。点击托盘图标可查看状态及最近文件。关闭窗口会保留后台任务，退出程序会停止监听和传输。

**双向删除会影响真实文件。** 同步不能替代备份。已建立基线的文件在一端删除后，另一端没有新修改时也会删除。移除同步任务只清理此任务的本地索引和队列，保留两端文件。两端同时修改时保留本地版本，并把存在的远端版本另存为带 `.conflict-` 后缀的文件。

## 配置与认证

- [Google Drive](https://rclone.org/drive/) 选择 `drive`。建议创建自己的 OAuth 桌面应用并启用 Drive API，按业务需要选择访问范围。
- [Amazon S3](https://rclone.org/s3/) 选择 `s3` 和 `AWS`，再选择凭据链或访问密钥及区域。远端目录示例为 `my-bucket/docs`。
- [PikPak](https://rclone.org/pikpak/) 选择 `pikpak`，填写可以使用密码登录的账号和原始密码，高级设置通常选「否」。向导自动调用 [Rclone 的密码混淆接口](https://rclone.org/rc/#core-obscure-obscures-a-string-passed-in)，无需自行执行 `rclone obscure`。若服务商要求额外验证，请先在官方客户端完成验证。
- 已有连接可以复用已保存的令牌。旧版在新建连接时出现 HTTP 500 的用户可升级后重新添加失败的连接，正常使用的连接无需重建。实际支持的服务商和选项由当前 Rclone 提供，个别后端需要额外的工具或命令行配置。
- 如果需要高级配置，可使用同一份配置执行 [`rclone config`](https://rclone.org/commands/rclone_config/) 后重新检测。重新授权请使用原账号。切换账号或同步路径请新建任务，以免沿用旧的删除基线。
- 浏览器登录由系统浏览器处理。远端令牌等由 Rclone 保存，请保护配置文件。可以在 Rclone 中加密该文件，在设置中解锁，应用输入的解锁密码仅保留到退出或切换程序、配置文件为止。

## 删除存储连接

在 **设置 → Rclone → 管理连接** 或左侧 **存储连接** 找到目标，点击「删除连接」并确认。此操作只移除当前 `rclone.conf` 中对应的连接，影响所有使用该配置文件的程序。本地和云端文件均保留。若需撤销云平台授权，请在服务商的账号管理中操作。

关联任务（含已暂停任务）需要先移除。若别名、加密存储或组合存储仍引用此连接，请先解除引用。环境变量提供的连接请在对应环境中管理。

## 网络和资源

- 默认跟随 Windows 或 macOS 手动代理，未检测到手动代理时使用代理环境变量。修改系统代理后可在设置里重新检测。没有代理时可能直连。PAC、WPAD 和特定系统绕过规则暂不完全支持。
- 应用代理接受 HTTP、HTTPS、SOCKS5、SOCKS5H。主机、域名、网段绕过列表用于 HTTP 请求。自定义代理账号和密码保存在系统凭据库。测试连接访问 Rclone 下载站。
- 下载、授权、手动传输、自动同步共用代理配置。本机 RC 接口走回环。SFTP、FTP 使用各自的 Rclone 代理参数。启用代理时会拦截已知不能保证代理转发的 SMB、HDFS、Storj 等直接连接。组合后端、外部命令和服务商 SDK 有各自的网络行为，不能保证任意后端的全部流量都经代理。
- 本地使用系统文件通知，启动、恢复和新增目录时枚举对应目录。远端自动轮询所选目录，默认 15 秒，可设为 5 至 3600 秒。大目录仍有列表请求成本，云端变化不会在所有后端即时到达。按文件同步，空目录、符号链接、ACL 不做双向镜像。
- 默认 1 个并行同步任务、每任务 4 个传输、4 个 Rclone 检查线程。增大并发会增加磁盘、内存和网络负载。每个任务有自己的监听器，文件处理槽位按并行任务数共享。
- 应用状态保存在 Windows 的 `%APPDATA%\RcloneSync` 或 macOS 的 `~/Library/Application Support/RcloneSync`。便携包免安装，使用相同的用户目录。活动页仅保留当前运行最近 80 条记录。

## 构建与验证

开发使用 Go 1.26 或更新版本、Wails CLI v2.17.2。前端为内嵌静态资源，无需安装前端框架。Windows 依赖 WebView2，macOS 构建需要 Xcode Command Line Tools。

```sh
go mod download
go mod verify
go test -count=1 ./...
go vet ./...
go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.2
wails dev
```

测试使用临时目录、独立的 Rclone 配置和本机模拟代理。没有 Rclone 时会跳过相关集成测试。CI 安装校验过的 Rclone 并运行 Windows 与 macOS 测试，macOS 同时运行竞态检测。

推送到 `main` 执行双平台构建检查。推送指向通过验证提交的 `v*` 标签会重建两个平台，核对四个附件的名称和大小后发布 GitHub 预览版。Windows 包未做发布者签名，macOS 使用临时签名，未经 Apple Developer ID 签名和公证。
