# 同步策略调研与实测

2026 年 12 月 13 日 · Rclone Sync 1.0.0

## 为什么新换进来的文件显示更早的时间

假设两端上次同步的 `24ch.txt` 内容都是 A，日期为 12 月 10 日。随后用户从备份中取出日期为 12 月 5 日的 B，替换本地的 `24ch.txt`。现在本地是 B，云端仍是 A。B 的文件日期早于 A，但替换发生在上一次同步之后。只比较日期会把用户刚恢复的 B 覆盖掉。复制工具可能保留原文件的时间，例如 [Windows Robocopy 默认复制时间戳](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/robocopy)。

哈希回答的是内容是否相同。比较上次成功的内容和当前两端，才能区分单边变化与双边变化。哈希数值没有时间顺序。即使知道内容从 A 变成了 B，也无法据此证明用户做了编辑、覆盖粘贴还是删除后重建。

## 同步工具的公开做法

| 工具或接口 | 官方资料中的处理方式 | 对本项目的启示 |
| --- | --- | --- |
| [Rclone Bisync](https://rclone.org/bisync/#runtime-flow-details) | 保存前一次的两个文件列表，仅一边变动时会传播该版本，即使它的时间更早。删除和修改并存时保留改动。 | 将变化检测与双方分歧的裁决分开。可参考其[批量删除保护](https://rclone.org/bisync/#max-delete)。 |
| [Dropbox Nucleus](https://dropbox.tech/infrastructure/-testing-our-new-sync-engine) | 同时维护本地、远端、上次同步成功的三棵状态树。稳定的节点标识可以把移动表示为同一对象的位置变化。 | 保留上次成功状态，无须还原每次键盘、鼠标或磁盘操作。 |
| [Unison](https://github.com/bcpierce00/unison/blob/master/doc/unison-manual.tex) | 按路径跟踪上次共同内容，概念上用内容变化定义更新。实际检测会使用快速检查等优化。 | 单独碰一下时间不应强制双向传输。 |
| [FreeFileSync](https://freefilesync.org/manual.php?topic=synchronization-settings) | 双向同步用历史数据库判定方向。移动检测还依赖稳定文件 ID，条件不足时可以退化为复制和删除。 | 新路径和旧路径分别核对，不能单凭两个相同的哈希认定为移动。 |
| [Syncthing 同步机制](https://docs.syncthing.net/users/syncing.html)和[版本向量](https://docs.syncthing.net/specs/bep-v1.html) | 内容块有校验值，版本向量记录设备更新关系。真正的并发修改可能产生冲突副本。 | 多设备版本先后需要独立的历史信息。自动保留一个版本是本产品的选择，会有取舍。 |
| [OneDrive 增量接口](https://learn.microsoft.com/en-us/graph/api/driveitem-delta?view=graph-rest-1.0)和[Google Drive 变更接口](https://developers.google.com/workspace/drive/api/reference/rest/v3/changes) | 增量结果可能只报告项目最终状态。Google 的移除标记还可能表示失去访问权限。 | 不能把所有消失、权限错误或不完整列表直接当作删除。 |

各产品的默认冲突策略不同。例如 [Dropbox](https://help.dropbox.com/organize/conflicted-copy) 和 Syncthing 可能保留多个版本。Rclone Sync 按本项目的要求不在同步目录生成冲突副本。真正的双端分歧才依据修改时间处理，平局采用本机版本。

## 真实 Rclone 对照实验

在 Windows 的独立临时目录中，使用 Rclone v1.76.1。先让两端文件都包含 `AAAA`、时间为 12 月 10 日 03:00 UTC，再分别更改内容或时间。测试包含未变化的对照文件，避免触发 Bisync 的全量变更保护。两组 Bisync 各自使用独立工作目录，一组使用默认比较方式，另一组显式指定 `--compare size,modtime,checksum`。本项目通过真实 Rclone 的 RC 接口执行单文件操作。

| 实验 | Bisync 默认 | Bisync 开启校验 | Rclone Sync 新规则 |
| --- | --- | --- | --- |
| 本地换成同样长的 B，时间为 12 月 5 日 | B 传到云端 | B 传到云端 | B 传到云端 |
| 本地换成同样长的 B，时间仍为 12 月 10 日 | 两端仍不一致 | B 传到云端 | 收到事件或检测到本地文件标识、变更标记变化后，核对内容并传播 B |
| 只改时间，内容不变 | 对端日期更新 | 对端日期更新 | 不为时间差异重写内容 |
| 本地删除，云端未改 | 双方删除 | 双方删除 | 完成复核后双方删除 |
| 本地删除，云端另有改动 C | 恢复 C | 恢复 C | 恢复 C |
| 两端各自改成不同内容 | 两个冲突文件 | 两个冲突文件 | 修改时间较新者覆盖旧版，平局保留本地 |

[被测的旧时间优先代码](https://github.com/x0fun1/Sync-gui/blob/e0d3bd5a77bcd18680ae8a05e371f838d448549f/internal/syncer/decision.go)在第一行会恢复 A，并且可能漏掉离线期间保持大小和修改时间不变的替换。对应回归场景见[哈希测试](../internal/engine/hash_test.go)、[首次合并与删除保护](../internal/engine/safety_test.go)和[多客户端测试](../internal/engine/multidevice_test.go)。

## 本项目保留什么记录

应用复用[现有 bbolt 数据库](../internal/state/store.go)。按任务和相对路径保存上次成功配对的两端状态、文件大小、时间、可用校验值和标识。扫描记录用于找候选路径，待处理队列存储事件、重试时间和修订号。未完成的操作不会提前写成同步成功。

- `24ch.txt` 在原路径由 A 变成 B，属于一次内容更新。编辑器也可能通过写临时文件再替换原件完成保存，[fsnotify 的说明](https://github.com/fsnotify/fsnotify#watching-a-file-doesnt-work-well)解释了这种情况。收到删除事件后要复查文件是否仍然缺失。
- `A.txt` 消失、`B.txt` 出现，是两个路径。当前按各自的历史分别判断新增和删除。相同内容可以是一次复制，不能证明用户执行了重命名。
- 新客户端第一次连接时没有共同历史。空目录自动补齐。带有旧文件的新设备也可能把其他设备先前已删除的文件作为新增上传。要跨全新设备识别历史删除，需要共享删除记录或可靠的服务商变更历史。
- Windows 的 [ChangeTime](https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_basic_info) 和 macOS 的 [inode 与状态变更时间](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/stat.2.html)用来筛选需要校验的本地文件。这些字段不参与新旧排序。
- [PikPak 文档](https://rclone.org/pikpak/)说明有些文件的 MD5 为空。必要时使用 [Rclone 单文件流式校验](https://rclone.org/rc/#operations-hashsumfile-produces-a-hash-for-a-single-file)。如果云端既没有可用的哈希或版本变化，又保持大小和时间不变，仅靠目录轮询无法保证发现改写。

哈希在这里用于同步比对。文件内容、时间与存储服务返回的校验值都可能被改变，本方案不能充当防篡改审计或备份系统。
