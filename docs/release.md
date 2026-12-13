## Rclone Sync 0.2 预览版

- 在设置里下载并校验 Rclone，或选择已有程序和配置文件。通过 Rclone 向导添加存储并完成浏览器授权。
- 可切换系统代理和自定义 HTTP、HTTPS、SOCKS5 代理，测试连接并保存并发限制。
- 支持同步任务草稿、自动上传和下载、暂停与恢复、手动文件传输、任务状态持久化和托盘活动显示。
- 使用新的双向文件夹图标。macOS 使用原生菜单栏，不再修改 Go 模块缓存。

## 选择下载包

| 系统 | 安装版 | 免安装版 |
| --- | --- | --- |
| Windows x64 | `RcloneSync-windows-x64-setup.exe` | `RcloneSync-windows-x64-portable.zip` |
| macOS Intel / Apple Silicon | `RcloneSync-macos-universal.dmg` | `RcloneSync-macos-universal-portable.zip` |

安装包和免安装包都将应用状态保存在当前用户目录。Windows 程序未做发布者签名。macOS 为本地临时签名，未经 Apple Developer ID 签名与公证。

## 首次使用

打开「设置 → Rclone」安装或检测引擎，再添加存储连接。云端变更通过自动轮询发现。本版本会同步删除，请先使用有备份的测试目录。网络代理和第三方存储协议的限制见 [使用说明](https://github.com/x0fun1/Sync-gui#readme)。
