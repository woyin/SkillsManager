# 崩溃中断的备份与恢复：落盘状态与安全恢复步骤

**日期**：2026-12-13
**适用版本**：当前 `internal/backup`（备份 = `<data>/backups/<name>.tar.gz`，恢复 = `sm restore`）
**范围**：进程被 `SIGKILL` / 断电式中断后的落盘状态、恢复路径与限制。本文所有状态
与命令均为实测结果（见第 7 节），不是推断。

## 1. 结论摘要

| 崩溃点 | SIGKILL 后的落盘状态 | 是否一致 | 恢复方式 |
| --- | --- | --- | --- |
| 备份发布前（写 `.tar.gz` 中途） | 残留 `<data>/backups/.backup-*` 半成品；`<name>.tar.gz` 不存在；已有归档逐字节不变 | 一致（没有发生任何替换） | 无需恢复，重新执行 `sm backup` 即可 |
| 恢复：多文件替换中途 | 部分目标已是新内容、部分仍是旧内容，个别目标可能缺失（原件留在同目录 `.sm-restore-*/old`） | **不一致（混合内容）** | 回退：显式恢复 `pre-restore-*` 归档；前进：显式重跑同一归档 |
| 恢复：SQLite 提交中途 | 出现 `<data>/sm.db-journal`（热日志）；`sm.db` 可能未变（事务未提交）或被部分写入 | `sm.db` 待回滚或损坏 | 先直接显式恢复；若被护栏拒绝，人工移出 `sm.db` 及旁路文件后再恢复 |

设计上**没有**跨文件的原子替换，也**不会**在"无法确定现状"时自动覆盖数据：恢复
只在能先拍出一份 `pre-restore` 归档时才会替换文件。因此崩溃后的收敛必须由操作者
显式发起，这一点是有意为之，不是缺口。

## 2. 机制（决定了下表能成立的原因）

1. 备份先写 `.backup-*` 临时文件，`writeArchive` + `Sync` 全部成功后才 `rename`
   成 `<name>.tar.gz`。发布是原子的：要么完整可见，要么完全不可见。
2. `List` 只列出以 `.tar.gz` 结尾的条目，所以残留 `.backup-*` 不会被当成备份。
3. 恢复先在临时目录完整校验归档（含 `PRAGMA quick_check`），再拍一份
   `pre-restore-<时间戳>` 归档（同样是"先写临时文件再 rename"），最后才动 live 文件。
   **pre-restore 归档一定先于任何替换发布**。
4. 每个文件替换 = `写 <parent>/.sm-restore-*/next` → `rename(target → old)` →
   `rename(next → target)`。三次操作之间都可能被 SIGKILL，因此存在"目标缺失、
   原件只在 `.sm-restore-*/old` 里"的窗口。
5. SQLite 最后提交，走 online backup（`copyDatabase`）直接写入 live `sm.db`，
   不是 rename。中断会留下 `sm.db-journal`。

## 3. 判断"恢复是否被中断"

按下表只读检查，不要先删任何东西：

```bash
DATA=~/.sm/data; REG=~/.sm/registry; PROF=~/.sm/profiles

# a) 备份存档与半成品
ls -1t "$DATA/backups"                       # 看到 <name>.tar.gz 与 pre-restore-*
ls -la "$DATA/backups" | grep '\.backup-'    # 有 = 某次备份在发布前被中断（K 场景）

# b) 残留暂存目录（可能保存唯一旧副本）
find "$REG" "$PROF" -maxdepth 6 -name '.sm-restore-*' -type d

# c) 数据库与旁路文件
ls -l "$DATA"/sm.db*
```

- 只有 `.backup-*` 而没有新的 `.tar.gz`：备份被中断，live 数据未受影响。
- 有 `.sm-restore-*` 目录、或同一技能目录下内容新旧混杂：恢复被中断在替换阶段。
- 有 `sm.db-journal` / 非空 `sm.db-wal`：恢复中断在数据库提交阶段，需要第 5 节。

## 4. 回退恢复：显式恢复 pre-restore 归档（推荐）

`pre-restore-*` 是在本崩溃恢复开始前、任何文件被替换之前拍下的完整一致状态。

```bash
FLAGS="--data $HOME/.sm/data --registry $HOME/.sm/registry --profiles $HOME/.sm/profiles"

# 1) 只读校验：列出将被覆盖的目标，并校验归档内的 SQLite 快照
sm $FLAGS restore pre-restore-20261213-082331.185593000 --dry-run

# 2) 显式恢复（会先自动再拍一份 pre-restore，因此失败也不会丢现状）
sm $FLAGS restore pre-restore-20261213-082331.185593000
```

要点：

- 用**完整存档名**（去掉 `.tar.gz`），不要用 `--latest`：刚崩溃的现场通常多出
  若干 `pre-restore-*`，`--latest` 可能选到不是你要的那一份。
- 恢复会 recreate 缺失的目标文件，也会把残留 `.sm-restore-*` 目录一并留在原地
  （见第 6 节），不会自动删除。
- 恢复完成后按第 6 节校验 SQLite 与文件内容。

## 5. 数据库被部分写入：人工隔离后恢复

实测有两种落盘形态，两者都必须先解决数据库才能恢复：

1. **热日志尚未提交**：`sm.db` 大小不变，只有 `sm.db-journal`。下次以读写方式打开时
   SQLite 会回滚该日志，恢复可以直接成功（实测出现多次）。
2. **`sm.db` 被部分写入**（观测到 40 KiB / 2.3 MiB / 2.8 MiB）：恢复会在拍
   `pre-restore` 归档时被护栏拒绝，命令输出：

   ```
   restore failed: creating pre-restore backup: snapshot database: attempt to write a readonly database (776)
   ```

   或（旁路文件仍在原地的隔离路径）：

   ```
   cannot isolate damaged database while <path> may be active
   ```

两者都是护栏，不是 bug：只读连接无法回滚热日志，而旁路文件里可能含已提交数据，
不能默认丢弃。此时实测的恢复步骤（本会话通过 CLI 端到端验证）：

```bash
mkdir -p ~/.sm/data/quarantine
mv  ~/.sm/data/sm.db ~/.sm/data/quarantine/
for s in -journal -wal -shm; do
  [ -e "$HOME/.sm/data/sm.db$s" ] && mv "$HOME/.sm/data/sm.db$s" "$HOME/.sm/data/quarantine/"
done

sm $FLAGS restore pre-restore-20261213-082331.185593000
```

- 被拒绝的那次恢复**没有替换任何文件**，也没有产生新备份（实测：注册表内容仍是
  中断后的值，`backups/` 只多出崩溃前那份 `keep.tar.gz`）。
- `~/.sm/data/quarantine/` 里保留着"中断现场"的库与日志，**确认恢复无误前不要删除**；
  它可能是唯一还能回滚出中断前未提交数据的地方。
- 移出是最后手段；只要第 4 节的恢复能成功，就不要动数据库文件。

## 6. 恢复后校验

```bash
sm $FLAGS restore <name> --dry-run          # 归档自校验（含归档内 SQLite 快照）
sqlite3 ~/.sm/data/sm.db 'PRAGMA quick_check;'          # 期望输出 ok
sqlite3 ~/.sm/data/sm.db '.tables'                     # 当前 schema 的表
sqlite3 ~/.sm/data/sm.db 'SELECT count(*) FROM installations;'
cat ~/.sm/registry/skills/global/<skill>/SKILL.md      # 抽查文件内容
```

没有 `sqlite3` 时：`sm $FLAGS restore <name> --dry-run --json` 会走
`Preview → copyDatabase` 的 `quick_check` 校验归档内的数据库快照；live 库的校验
则需要 `sqlite3` 或再次 `sm backup`（备份成功即说明 live 库通过 `quick_check`）。

残留清理（只在校验通过后人工执行）：

- `<data>/backups/.backup-*`：未发布的半成品，可安全删除。
- `<parent>/.sm-restore-*`：暂存目录，恢复成功后才是垃圾；**恢复前删除可能丢掉唯一旧副本**。

## 7. 复现与实测证据

```bash
go test ./internal/backup -run 'TestCrash|TestRestoreRecoversTargetLeftMissingByCrash|TestRestoreConvergesWhenReappliedToMixedState' -count=1 -v
```

测试用真实子进程 + 真实 `SIGKILL`：命中窗口后先 `SIGSTOP` 冻结（消除"检测到"与
"终止"之间的漂移），再 `SIGKILL`，并断言终止信号确为 `SIGKILL`。崩溃点不依赖生产
代码里的测试钩子，由文件系统可观测量触发。若 CI 负载把轮询推迟到窗口之后（子进程已
正常结束），测试在全新夹具上重试，最多 3 次；3 次都未命中则失败，不会静默跳过。

| 测试 | 覆盖 |
| --- | --- |
| `TestCrashDuringBackupPublishKeepsPreviousArchive` | 写归档 ≥64 KiB 后强杀：最终名未发布、旧归档 sha256 不变、`List` 不受残留影响、重启后可备份并还原 |
| `TestCrashMidRestoreFileReplacementIsRecoverable` | 已有 ≥3 个文件被替换后强杀：混合内容非一致、从 `pre-restore` 归档显式恢复后 240 个文件全部回到旧内容、`sm.db` marker 与 `quick_check` 一致 |
| `TestCrashDuringDatabaseCommitIsRecoverable` | 全部文件替换完、`sm.db` 提交中途强杀：`sm.db-journal` 必现；两条恢复分支（热日志回滚 / 776 护栏 → 人工隔离）都收敛到一致状态，恢复后的库可写 |
| `TestRestoreRecoversTargetLeftMissingByCrash` | 确定性复现"目标缺失 + 残留 `.sm-restore-*/old`"的 rename 间隙，恢复补回目标且不动残留目录 |
| `TestRestoreConvergesWhenReappliedToMixedState` | 确定性复现混合内容后显式重跑同一归档（前进路径）收敛到归档状态 |

本会话对 `TestCrashDuringDatabaseCommitIsRecoverable` 连跑 8 轮：5 轮为"热日志未提交→
回滚后恢复成功"，3 轮为"sm.db 被部分写入→776 护栏→人工隔离后恢复成功"，无失败。
第 4、5 节的命令形式另在临时目录里用真实 CLI 端到端验证（含 `sqlite3` 被强杀产生的
真实热日志）。

## 8. 限制

1. **没有跨文件原子性**：恢复对 240 个文件逐个 rename，任何时刻强杀都可能留下混合
   内容；不存在自动回滚，必须按第 4/5 节显式收敛。
2. **不自动隔离损坏库**：`776` 与 `may be active` 都是拒绝路径，需要人工 `mv`。
   这是为了避免"无法判断现状时覆盖唯一数据"。
3. **`sm backup --rotate N` 会把 `pre-restore-*` 计入保留数**，可能先删掉恢复锚点。
   崩溃后不要立即 rotate，先完成恢复与校验。
4. **残留目录会进入后续备份**：`.sm-restore-*` 在校验通过前不能删；未清理时后续备份
   会把它一起打包（体积膨胀），但不会影响还原正确性。
5. **pre-restore 归档不存在时**：说明崩溃发生在它发布之前，此时任何替换都还没发生，
   live 数据完好，直接重新执行原操作即可（不要尝试"猜"中间状态）。
6. **"前进"恢复依赖同一个归档仍完整可用**；若该归档也损坏或被 rotate 删除，只能走
   第 4 节的回退路径。
7. 崩溃测试用 `syscall.SIGKILL`，构建标签为 `!windows`；仓库 CI 目标平台为
   Linux/macOS（不含 Windows）。
