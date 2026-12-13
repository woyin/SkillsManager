# 掉电（Power Loss）恢复验证 — R3

本文件记录 SkillsManager 在**突然掉电**（非进程被杀）后的可恢复性验证方法、实测结果、掉电后恢复步骤与边界。配套脚本：`scripts/power-loss/`。

## 1. 结论摘要

| 编号 | 结论 | 证据 |
| --- | --- | --- |
| R3-OK-1 | 备份归档"临时文件 → fsync → rename"发布，未完成发布的 `.backup-*` 残片不污染恢复 | s1：残片保留、restore 退出 0、registry 逐字节复原 |
| R3-OK-2 | 最新归档被截断时 restore 明确失败（退出 1，`unexpected EOF`）且**不覆盖**现有配置；改恢复旧归档成功 | s2 |
| R3-OK-3 | WAL 尾部在半帧处丢失后 SQLite 恢复一致：`integrity_check=ok`，行数落在 [20,25]，之后可继续写入 | s3 |
| R3-OK-4 | 主库截断且**无** WAL 时自动隔离损坏库并恢复：registry 复原、`integrity_check=ok`、行数 20→20 | s4 |
| R3-OK-5 | **默认拒绝**是预期行为：主库损坏且存在非空 `-wal` 时 restore 拒绝（退出 1，点明 `sm.db-wal … may be active`） | s5：`refuses-by-default`、`refusal-names-wal` |
| R3-OK-6 | 拒绝时**原件逐字节保留**：`sm.db`、`sm.db-wal` 哈希不变，好归档仍在，不产生半恢复状态 | s5：`originals-preserved`、`good-archive-intact` |
| R3-OK-7 | 掉电损坏的 profile 不让 CLI 崩溃；restore 后恢复成逐字节相同内容 | s6 |
| R3-OK-8 | 组合崩溃（损坏库 + 撕裂 profile + 残留临时归档）一次 `restore --latest` 全部复原 | s7 |
| R3-OK-9 | 隔离恢复步骤可执行且可验证：确认无连接 → 整组移出到独立目录 → 按名恢复好备份 → 完整性与行数校验 → 建立新基线备份 | s8：13 项全 PASS |
| R3-WARN-1 | `internal/backup` 只对文件 fd 做 `Sync()`（2 处），发布/恢复的 `rename` 前后**没有父目录 fsync**，掉电后发布结果可能整体丢失（源码级判断，未实证） | 见第 5 节 notes |
| R3-WARN-2 | `sm profile list` 对撕裂的 profile 静默容忍（列表仍显示可用，只有 `profile show` 报错） | s6 WARN |

实测（`./scripts/power-loss/run.sh`）：**41 项检查，41 PASS / 0 FAIL**，另有 3 条 WARN。

## 2. 运行方式

```bash
# 全部场景（退出码 0 = 全部断言通过）
./scripts/power-loss/run.sh

# 只跑某几个场景 / 保留现场 / 机器可读
./scripts/power-loss/run.sh -only s5,s8 -keep
./scripts/power-loss/run.sh -json
```

`-json` 模式下 stdout 只有 JSON（诊断信息走 stderr）。

前置条件：`go`、`sqlite3`（只用于对**临时目录内的副本**做 `PRAGMA integrity_check`）、`lsof`（可选，用于"无活跃连接"断言；缺失时跳过该检查）。脚本自己 `go build` 当前工作树的 CLI，全部数据落在 `os.MkdirTemp` 出来的临时目录；退出码非 0 时保留现场并打印路径。

## 3. 隔离与安全边界

- 只在分配的隔离工作树内运行；不推送、不发布、不调用子代理。
- CLI 一律用显式 `--data/--registry/--profiles` 指向临时目录，并把 `HOME`、`TMPDIR` 重定向到临时目录，因此不会读写 `~/.sm`。
- 不安装任何系统软件；不触碰已有 colima/orbstack 实例与宿主机配置；不改真实数据。
- 与"CLI SIGKILL"类验证不重叠：SIGKILL 保留页缓存，本脚本验证的是**页缓存也丢失**后的落盘状态。

## 4. QEMU 真机断电路线：探测了，但给不出需要的证据

按允许的方式（官方镜像 + 校验和 + 一次性目录 + 无特权 + 不安装）实际做了一次探测，全部痕迹都在 `/tmp/r3pow/qemu/`：

| 步骤 | 结果 |
| --- | --- |
| `curl` 下载 `alpine-virt-3.22.2-aarch64.iso`（官方 dl-cdn） | 80,252,928 字节 |
| `shasum -a 256 -c …iso.sha256` | **OK**（校验通过） |
| 用 `7z` 从 ISO 提取 `boot/vmlinuz-virt`、`boot/initramfs-virt` | 成功，直接用 `-kernel/-initrd` 引导，无需装 bootloader |
| `qemu-system-aarch64 -M virt -accel hvf … -serial stdio` | 启动到 `Linux 6.12.51-0-virt aarch64`，串口出现 `login:`，`root` 登录进 shell |
| `ls /dev/vd*` | 虚拟盘可见（`/dev/vda` = 一次性 128 MiB raw 镜像） |
| `command -v mkfs.ext4` / `ls /media/cdrom/apks/ | grep e2fs` | **都缺失**：live 镜像不含 e2fsprogs，CD 上也没有对应 apk |

在这个探测结果上停下，理由是两个**技术性**阻断，不是省事：

1. **没有 ext4 可格式化**：live 镜像无 `mkfs.ext4`，CD 无 e2fsprogs apk；要格式化就得在 guest 里装包（与"不安装"约束冲突），或改用 FAT（无日志、无 fsync/rename 语义，对 SQLite 与本次问题没有代表性）。
2. **即使格式化成功，这个宿主也复现不出真正的掉电边界**：本机掉电等价于 `kill -9 qemu`，但宿主页缓存不会因进程被杀而丢失——guest 写到镜像、qemu 还没 fsync 的数据，仍留在 macOS 页缓存里，重启 guest 后照样读得到；若改用 `cache=none/O_DIRECT`，未 fsync 的写又已直接落到稳定存储。也就是说：**在 macOS 上、无 root 缓存控制（`purge`/`F_FULLFSYNC` 层面）或块层故障注入（`dm-flakey` 需 Linux root）时，VM 断电无法检验"未 fsync 的写入是否丢失"**，而这正是 R3-WARN-1 唯一待证的问题。

结论：QEMU 路线在本次环境里**代价高且证据力不足**，故按任务允许的降级路径，用崩溃镜像模拟交付断言；真机/块层验证留给有 Linux root 或真实硬件的环境（第 9 节给了接法）。

## 5. 崩溃模型（crash image）与它的边界

脚本不杀进程，而是先构造**崩溃镜像**——复现掉电瞬间的落盘形态——再让**全新进程**在镜像上运行：

| 原语 | 复现的物理现象 |
| --- | --- |
| `truncateLostTail` | 未 fsync 的尾部整段丢失（文件比元数据短） |
| `tornInPlace` | 非原子原地重写在 512B 扇区级别撕裂：前缀保留、其余清零、尾部半扇区垃圾 |
| `tornSQLiteWAL` | WAL 在帧中间被截断（丢掉半个帧） |
| `leftoverBackupTemp` | 备份在 `CreateTemp` 与 `rename` 之间掉电，留下 `.backup-*` 残片 |

**边界**：
- 证明的是"给定这些落盘形态，程序能否恢复"，不是真实 ext4/APFS 日志与缓存顺序的完整复现；
- 镜像构造点由 `-seed`（默认 `20261213`）决定，可复现；
- 不覆盖硬件层面：写缓存重排、FUA/flush 丢失、RAID 条带撕裂；
- 不覆盖文件系统语义：未做目录 fsync 时 rename 是否丢失取决于文件系统（R3-WARN-1 未被实证的原因，见第 4 节）。

## 6. 检查项

| 场景 | 构造的掉电形态 | 断言 |
| --- | --- | --- |
| s1 | 备份进行中掉电：残留 `.backup-*` 撕裂临时文件 + profile 撕裂 | restore 退出 0；registry 逐字节复原；残片不被当作备份 |
| s2 | 最新归档撕裂（"先发布后落盘"的反向验证） | restore 明确失败；现有配置不被覆盖；旧归档可恢复 |
| s3 | WAL 丢尾（半帧） | 崩溃后 `integrity_check=ok`；行数 ∈ [20,25]；备份成功；再次写入成功 |
| s4 | 主库截断一半、无 WAL | 镜像确实损坏；restore 成功；registry 复原；`integrity_check=ok`；行数 20→20 |
| s5 | 主库截断一半 + 非空 `-wal` | **默认拒绝**（退出 1、点明 WAL）；拒绝后 `sm.db`/`-wal` 哈希不变；好归档仍在 |
| s6 | profile 原地重写被撕裂 | `list`/`show` 不 panic；restore 后 profile 逐字节相同 |
| s7 | 组合崩溃 | 一次 restore 全部复原，`integrity_check=ok`，行数 20 |
| s8 | s5 形态 + 按手册隔离恢复 | 无活跃持有者；整组移入独立目录且内容与崩溃时一致；按名恢复好后 `integrity_check=ok`、行数 20、registry/profiles 逐字节复原；可建立新基线备份 |

## 7. 为什么不加 `--force`：拒绝是预期行为

`internal/backup/restore.go` 的隔离守卫选择"当 `-wal` 非空时绝不隔离损坏库"，理由是它无法区分"活跃写者"与"已死进程留下的 WAL"。这条保守策略**保持不变**：猜错的代价是覆盖活跃写者的数据。

因此 CLI 不新增 `--force`，恢复责任交给手册化的人工判断（下一节）：先证明没有连接持有数据库，再把整组文件**移走（不删除）**，最后从**指定名字**的好备份恢复。s5 用断言固定"拒绝 + 原件不动"，s8 用断言固定"隔离后可以恢复"，两条行为都不会被后续改动悄悄改掉。

## 8. 掉电后恢复步骤（s8 已实测）

前提：备份归档可用，且**确认没有进程在写这个数据库**。

1. **停止一切写入者**：退出所有 `sm` 命令、Web 面板、任何打开该库的进程。
2. **确认无持有者，并先检查备份可用性**：
   ```bash
   pgrep -fl "sm " || true
   lsof -t ~/.sm/data/sm.db || echo "no holder"
   sm restore --dry-run --latest
   ```
   若 `restore --dry-run` 报归档损坏，说明最新归档本身是撕裂的那份，改用更早的备份：`sm restore <name> --dry-run`。
3. **整组移出，不删除**（主库 + 三个 sidecar，缺哪个跳哪个）：
   ```bash
   Q=~/.sm/data/sm.db.quarantine.$(date +%Y%m%d-%H%M%S)
   mkdir -p "$Q"
   for s in "" -wal -shm -journal; do
     [ -e ~/.sm/data/sm.db$s ] && mv ~/.sm/data/sm.db$s "$Q"/
   done
   ls -l "$Q"
   ```
   移出后 `~/.sm/data` 里不应再有 `sm.db*`。`$Q` 保留供取证，确认无事后再自行清理。
4. **按名恢复指定好备份**（不要用 `--latest`）：
   ```bash
   sm restore <name>
   ```
5. **校验完整性与内容**：
   ```bash
   sqlite3 ~/.sm/data/sm.db "PRAGMA integrity_check;"            # 期望 ok
   sqlite3 ~/.sm/data/sm.db "SELECT count(*) FROM installations;" # 对比掉电前
   sm profile list && sm check
   ```
6. **建立新基线**：`sm backup --name post-recovery`，避免继续依赖掉电前的旧归档。

s8 对上述步骤的机器断言：`no-active-holder`、`quarantine-move`（移出 3 个文件）、`originals-kept`（隔离副本与崩溃字节哈希一致）、`restore-named-backup`、`integrity-ok`、`rows-restored`（20 行）、`registry-identical`、`profiles-identical`、`new-baseline-backup`。

## 9. 未验证 / 限制

- **第 2、3 步是人工判断步骤**：依赖"确认无写者"。脚本用 `lsof` 近似证明，在跨主机、NFS、容器共享目录下该结论不可靠；此时应先停掉所有可能的写入方，或整体从备份机恢复。
- 崩溃镜像是合成的：能证明应用逻辑在这些落盘形态下正确，不能替代真机断电。
- 未在真实 Linux 内核 + ext4（或 APFS 本地盘）上做断电复现；R3-WARN-1 的"rename 不持久"仍未被实证（第 4 节说明了为什么本机做不到）。
- 未验证真实硬件写缓存、NVMe flush 丢失、SSD FTL 行为，也未验证 `backups/` 目录项整体丢失后的行为。
- s3 的行数区间 [20,25] 是"最后一次事务可能丢失也可能保留"的合法集合（WAL+NORMAL 明确不保证最近提交的持久性），不对更细的边界做断言。
- 本目录断言是独立补充，不替代 `go test ./...`；既有单测不使用崩溃镜像。

## 10. 后续：有 Linux root 或真机时怎么补最后一块证据

1. 在 Linux 上用 `dm-flakey`（可选 `error_behavior=drop`）给 ext4 分区注入写丢失，或在真机上做物理断电；
2. 复现对象就是 R3-WARN-1：`create → write → fsync(file) → rename`，不 fsync 父目录，掉电后检查目标是否存在；
3. 若确认会丢，给 `internal/backup` 的发布（`backup()` 的 rename）与 `restore.commit()` 的 rename 链补父目录 fsync；
4. 断言层可直接复用本目录的 s1/s8 判定方式，只需把"崩溃镜像构造"换成"真实断电后重启"。
