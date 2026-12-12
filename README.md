# Rclone Sync

轻量化的双向文件夹同步桌面应用，使用 Rclone 作为云存储传输引擎。

## 当前状态

当前为预览版本。同步引擎已有可测试的双向同步闭环，包括本地文件变更监听、远端自动轮询、Rclone RC 传输适配器、冲突保留、有限并发和 bbolt 持久化队列。窗口目前仍是状态展示外壳，尚未接入任务创建、Rclone 认证、代理设置和同步引擎生命周期控制；因此现阶段发布包不能通过图形界面配置并运行同步任务，不适合用于真实数据。

## 运行依赖

- Go 1.23 或更新版本（仅开发需要）。
- 已安装的 Rclone 命令行程序，并已通过 `rclone config` 配置远端及认证。Rclone 不随预览包捆绑。
- Windows 11 或 macOS 运行环境。macOS 预览包尚未签名或公证，首次打开时可能需要在系统设置中手动允许。

## 测试

```powershell
go test ./...
```

双向集成测试使用 `PATH` 中的 Rclone 和临时本地目录；未安装 Rclone 时，该集成测试会跳过。

## Release 构建

推送 `v*` 格式的 tag 后，GitHub Actions 会运行测试，并在一个 GitHub prerelease 中发布四个预览包：Windows x64 安装器与便携 ZIP、macOS Universal（Apple Silicon 与 Intel）DMG 安装镜像与 `.app` 便携 ZIP。

```powershell
git tag v0.1.0-preview.1
git push origin v0.1.0-preview.1
```
