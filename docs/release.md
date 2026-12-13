## Rclone Sync 1.0.1

### 特殊字符文件名

- 修复 Windows 上传含全角冒号 `：`、问号 `？`、竖线 `｜` 等字符的文件时出现 `remote object not found` 的问题。同步文件夹、手动传输、云端检查、哈希校验和删除使用同一套路径转换。
- 文件传输找不到源文件时，提示中会标明本地或云端及相关文件名。遇到无法无损转换的本地名称，会在队列中提示「检查文件名」，避免反复重试。
- 升级时只重新核对文件名映射改变的同步记录。旧记录不会作为删除另一端文件的依据。[文件同步规则](https://github.com/x0fun1/Sync-gui/blob/v1.0.1/docs/sync-rules.md)

### 开机自动启动

在 **设置 → 启动设置** 中打开「开机自动启动」。开关默认关闭，修改后自动保存，仅影响当前用户。登录后程序在托盘运行，继续已启用的任务。暂停的任务保持暂停。加密的 Rclone 配置仍需手动解锁。

### 从 1.0.0 升级

先从托盘退出旧版，再安装新版或替换便携版。无需重建任务、重新授权或修改上述文件名。如果此前暂停了任务，升级后点击任务的「启用」即可重新核对失败文件。建议使用同一云端目录的其他电脑也升级到本版。

移动便携版或移除 macOS 应用前请先关闭自启动。macOS 用户请将应用放在固定目录后再启用，系统如有提示，请允许该登录项运行。

## 选择下载包

| 系统 | 安装版 | 免安装版 |
| --- | --- | --- |
| Windows x64 | `RcloneSync-windows-x64-setup.exe` | `RcloneSync-windows-x64-portable.zip` |
| macOS Intel / Apple Silicon | `RcloneSync-macos-universal.dmg` | `RcloneSync-macos-universal-portable.zip` |

安装包和免安装包都将应用状态保存在当前用户目录。Windows 程序未做发布者签名。macOS 为本地临时签名，未经 Apple Developer ID 签名与公证。

## 首次使用

打开「设置 → Rclone」安装或检测引擎，再添加存储连接。云端变更通过自动轮询发现。本版本会同步删除，请先使用有备份的测试目录。网络代理和第三方存储协议的限制见 [使用说明](https://github.com/x0fun1/Sync-gui#readme)。
