#!/usr/bin/env bash
# scripts/linux-smoke.sh — Linux 实机离线烟测（R4）
#
# 目的：在真实的 Ubuntu 用户态里运行编译出来的 Linux 二进制，用真实文件系统
# 与真实 git 覆盖四类 CLI 行为：backup/restore、history/rollback、drift、迁移。
# CI 的 linux job 在 Go 测试之后调用本脚本（见 .github/workflows/ci.yml 的 linux
# job「Linux binary smoke」步骤），因此这份 smoke 补的是「二进制真的能在 Linux
# 上跑通」这一层：容器只挂入编译产物与 runner 脚本，宿主 ~/.sm、仓库数据与
# 已有容器一律不参与。
#
# 设计约束（刻意如此）：
#   * 离线：容器内 --network none，全部夹具本地生成（本地 .git 仓库即 git 源）。
#   * 无特权：不传 --privileged、不加任何 cap，容器内以宿主 uid:gid 运行。
#   * 不碰真实数据：/work 是容器内 tmpfs，HOME/数据/注册表/profile 全在其中，
#     宿主只把二进制与运行脚本喂进容器。
#   * 不修改已有容器：每次新建一次性容器（名字带 pid），结束时强制删除。
#   * 保留跨盘路径：TMPDIR 不设置（默认 /tmp），而 /work 是独立 tmpfs，
#     因此每次 git 源克隆都真实经过「临时目录与数据目录不同文件系统」这条路径。
#     这是硬断言：/tmp 与 /work 若同盘，脚本直接失败，避免静默丢失覆盖。
#   * 全部断言硬失败：不吞错误，任何一项失败即非零退出。
#
# 用法：
#   scripts/linux-smoke.sh                            # 完整跑一遍
#   SM_SMOKE_BINARY=/path/sm scripts/linux-smoke.sh   # 用已有 linux 二进制，跳过编译
#   SM_SMOKE_KEEP=1 scripts/linux-smoke.sh            # 保留容器以便排查
#
# 可覆盖的环境变量：
#   SM_SMOKE_IMAGE       目标镜像（默认 sm-linux-smoke:ubuntu24.04，缺则自动构建）
#   SM_SMOKE_BASE_IMAGE  构建目标镜像的底板（默认 ubuntu:24.04）
#   SM_SMOKE_GOARCH      GOARCH（默认取自 docker info）
#   SM_SMOKE_BINARY      现成 linux 二进制路径（给了就不再编译）
#   SM_SMOKE_KEEP        非空则保留容器

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
IMAGE="${SM_SMOKE_IMAGE:-sm-linux-smoke:ubuntu24.04}"
BASE_IMAGE="${SM_SMOKE_BASE_IMAGE:-ubuntu:24.04}"
CONTAINER="sm-linux-smoke-$$"
WORKDIR="$(mktemp -d "${TMPDIR:-/tmp}/sm-linux-smoke.XXXXXX")"

log()  { printf '\033[1m==> %s\033[0m\n' "$*"; }
info() { printf '    %s\n' "$*"; }
die()  { printf '\033[31mERROR: %s\033[0m\n' "$*" >&2; exit 1; }

cleanup() {
  if [ -n "${SM_SMOKE_KEEP:-}" ]; then
    printf '\n容器保留：%s（docker rm -f %s 清理）\n' "$CONTAINER" "$CONTAINER"
    return
  fi
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
  rm -rf "$WORKDIR"
}
trap cleanup EXIT INT TERM

# ── 环境自检 ────────────────────────────────────────────────────────────────
command -v docker >/dev/null 2>&1 || die "找不到 docker；本脚本需要本地 Docker 才能跑真 Linux 二进制"
docker info >/dev/null 2>&1 || die "docker 不可用（daemon 未运行或当前用户无权限）"

if [ -z "${SM_SMOKE_GOARCH:-}" ]; then
  case "$(docker info --format '{{.Architecture}}' 2>/dev/null || echo unknown)" in
    aarch64|arm64) SM_SMOKE_GOARCH=arm64 ;;
    x86_64|amd64)  SM_SMOKE_GOARCH=amd64 ;;
    *) die "无法从 docker info 推断容器架构；请显式设置 SM_SMOKE_GOARCH" ;;
  esac
fi
info "容器架构 GOARCH=$SM_SMOKE_GOARCH"

# ── 准备 Ubuntu 底板（git 必需：本地 .git 仓库即离线 git 源）────────────────
ensure_image() {
  if docker image inspect "$IMAGE" >/dev/null 2>&1; then
    info "镜像已存在：$IMAGE"
    return
  fi
  log "构建目标镜像 ${IMAGE}（一次性，需要网络拉取 ${BASE_IMAGE} 并装入 git）"
  if ! docker image inspect "$BASE_IMAGE" >/dev/null 2>&1; then
    docker pull "$BASE_IMAGE" >/dev/null || die "拉取 $BASE_IMAGE 失败；可预先 docker pull 后重跑"
  fi
  local ctx="$WORKDIR/image"
  mkdir -p "$ctx"
  cat > "$ctx/Dockerfile" <<EOF
FROM $BASE_IMAGE
RUN apt-get update \\
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends git ca-certificates \\
 && rm -rf /var/lib/apt/lists/*
EOF
  docker build -t "$IMAGE" "$ctx" >/dev/null || die "构建 $IMAGE 失败"
}

# ── 准备 Linux 二进制 ──────────────────────────────────────────────────────
prepare_binary() {
  local out="$WORKDIR/sm"
  if [ -n "${SM_SMOKE_BINARY:-}" ]; then
    [ -f "$SM_SMOKE_BINARY" ] || die "SM_SMOKE_BINARY 不存在：$SM_SMOKE_BINARY"
    cp "$SM_SMOKE_BINARY" "$out"
    info "使用现成二进制：$SM_SMOKE_BINARY"
  else
    command -v go >/dev/null 2>&1 || die "找不到 go；请设置 SM_SMOKE_BINARY 指向已编译的 linux 二进制"
    log "交叉编译 linux/$SM_SMOKE_GOARCH 二进制"
    local version
    version="$(cd "$REPO_ROOT" && git rev-parse --short HEAD 2>/dev/null || echo unknown)"
    ( cd "$REPO_ROOT" && GOOS=linux GOARCH="$SM_SMOKE_GOARCH" CGO_ENABLED=0 \
        go build -trimpath -ldflags "-s -w -X github.com/woyin/skills-manager/cmd.Version=smoke-$version" -o "$out" . )
  fi
  chmod 0755 "$out"
  printf '    sha256  %s\n' "$(sha256sum "$out" | cut -d' ' -f1)"
}

# ── 说明当前代码版本（便于复跑时对账）─────────────────────────────────────
print_revision() {
  ( cd "$REPO_ROOT" && \
    printf '    commit  %s\n' "$(git rev-parse --short HEAD 2>/dev/null || echo unknown)" && \
    printf '    branch  %s\n' "$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)" && \
    if [ -n "$(git status --porcelain 2>/dev/null)" ]; then printf '    tree    dirty\n'; else printf '    tree    clean\n'; fi )
}

# ── 容器内 runner ──────────────────────────────────────────────────────────
write_runner() {
  cat > "$WORKDIR/runner.sh" <<'SMOKE_RUNNER_EOF'
set -u

SM=/sm
ROOT=/work

# HOME 指到 tmpfs 内；TMPDIR 保持未设置（默认 /tmp）以保留跨文件系统路径。
export HOME="$ROOT/home"
unset TMPDIR
export GIT_AUTHOR_NAME=sm-smoke GIT_AUTHOR_EMAIL=smoke@example.invalid
export GIT_COMMITTER_NAME=sm-smoke GIT_COMMITTER_EMAIL=smoke@example.invalid

mkdir -p "$HOME"
BLOCKS="$ROOT/blocks"
mkdir -p "$BLOCKS"

PASS=0
FAIL=0
FAILED_NAMES=""

pass() { PASS=$((PASS + 1)); printf '  \033[32mPASS\033[0m  %s\n' "$1"; }
fail() { FAIL=$((FAIL + 1)); FAILED_NAMES="$FAILED_NAMES
  - $1"; printf '  \033[31mFAIL\033[0m  %s\n' "$1"; }

assert_eq() {
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (want [$3], got [$2])"; fi
}
assert_file() {
  if [ -f "$2" ]; then pass "$1"; else fail "$1 (missing file $2)"; fi
}
assert_no_file() {
  if [ -e "$2" ]; then fail "$1 (unexpected $2)"; else pass "$1"; fi
}
assert_contains() {
  case "$2" in
    *"$3"*) pass "$1" ;;
    *) fail "$1 (missing [$3] in: $2)" ;;
  esac
}
assert_not_contains() {
  case "$2" in
    *"$3"*) fail "$1 (unexpected [$3] in: $2)" ;;
    *) pass "$1" ;;
  esac
}
run_ok() {
  local name=$1 rc=0 out
  shift
  out="$("$@" 2>&1)" || rc=$?
  if [ "$rc" -eq 0 ]; then pass "$name"; else fail "$name (exit $rc: $out)"; fi
}
run_exit() {
  local name=$1 want=$2 rc=0 out
  shift 2
  out="$("$@" 2>&1)" || rc=$?
  if [ "$rc" -eq "$want" ]; then pass "$name"; else fail "$name (want exit $want, got $rc: $out)"; fi
}

sha() { sha256sum "$1" | cut -d' ' -f1; }
count_backups() { find "$1/data/backups" -maxdepth 1 -name '*.tar.gz' 2>/dev/null | wc -l | tr -d ' '; }
json_field() { printf '%s' "$1" | sed -n "s/.*\"$2\":\"\\([^\"]*\\)\".*/\\1/p"; }

# 每个 block 一个隔离的 data/registry/profiles 三元组。
block_root() {
  local dir="$BLOCKS/$1"
  mkdir -p "$dir/data" "$dir/registry" "$dir/profiles"
  printf '%s' "$dir"
}
sm_at() {
  local root=$1
  shift
  "$SM" --data "$root/data" --registry "$root/registry" --profiles "$root/profiles" "$@"
}

# make_git_skill <block-root> <skill-name> [description]
# 造一个本地 git 仓库作为离线 git 源；路径以 .git 结尾，因此被判为 git URL，
# 注册出的 origin 是 tracking（可被 sm update 刷新）。
make_git_skill() {
  local root=$1 name=$2 desc=${3:-"linux smoke fixture skill for $2"}
  local repo="$root/src/$name.git"
  mkdir -p "$repo/skills/$name"
  git init -q -b main "$repo"
  {
    printf -- '---\n'
    printf 'name: %s\n' "$name"
    printf 'description: %s\n' "$desc"
    printf -- '---\n'
    printf '# %s v1\n' "$name"
  } > "$repo/skills/$name/SKILL.md"
  git -C "$repo" add -A >/dev/null
  git -C "$repo" commit -qm v1
  printf '%s' "$repo"
}

# ── 环境证据 + 跨盘前置条件 ────────────────────────────────────────────────
printf '环境\n'
printf '  %s\n' "$(head -1 /etc/os-release | tr -d '"')"
printf '  uname   %s\n' "$(uname -sr)"
printf '  uid     %s\n' "$(id -u)"
printf '  版本    %s\n' "$("$SM" --version)"
printf '  TMPDIR  %s\n' "${TMPDIR:-<unset，默认 /tmp>}"
printf '  文件系统 %s\n' "$(stat -f -c '%n=%T(dev %d)' /tmp /work | tr '\n' ' ')"

tmp_dev=$(stat -c %d /tmp)
work_dev=$(stat -c %d /work)
if [ "$tmp_dev" = "$work_dev" ]; then
  fail "容器布局：/tmp 与 /work 同盘，跨文件系统克隆路径未被覆盖"
else
  pass "容器布局：/tmp(dev $tmp_dev) 与 /work(dev $work_dev) 不同盘，跨盘路径被真实覆盖"
fi

# ── 1. backup / restore ───────────────────────────────────────────────────
printf '\n[1/4] backup / restore\n'
B="$(block_root backup)"
REPO="$(make_git_skill "$B" demo)"
run_ok "sm add 从离线 git 源注册（跨盘克隆）" sm_at "$B" add "$REPO"
REG="$B/registry/skills/global/demo/SKILL.md"
ORIG="$(sha "$REG")"

out="$(sm_at "$B" backup --name smoke1 --json)"
assert_contains "sm backup --json 返回 path" "$out" '"path"'
BUNDLE="$(json_field "$out" path)"
assert_file "备份归档落盘" "$BUNDLE"

printf '\n# mutated after backup\n' >> "$REG"
MUTATED="$(sha "$REG")"
if [ "$MUTATED" != "$ORIG" ]; then pass "变更后原件指纹已改变"; else fail "变更未生效，无法验证 restore"; fi

out="$(sm_at "$B" restore smoke1 --dry-run --json)"
assert_contains "restore --dry-run 报 applied=false" "$out" '"applied":false'
assert_eq "restore --dry-run 零写入" "$(sha "$REG")" "$MUTATED"

out="$(sm_at "$B" restore smoke1 --json)"
assert_contains "restore 报 applied=true" "$out" '"applied":true'
assert_eq "restore 逐字节还原原件" "$(sha "$REG")" "$ORIG"
if [ "$(count_backups "$B")" -ge 2 ]; then pass "restore 前自动创建 pre-restore 备份"; else
  fail "restore 未留下 pre-restore 备份（当前 $(count_backups "$B") 份）"
fi

sm_at "$B" backup --name s2 --json >/dev/null
sm_at "$B" backup --name s3 --rotate 2 --json >/dev/null
assert_eq "backup --rotate 2 只保留 2 份" "$(count_backups "$B")" 2

# ── 2. history / rollback ─────────────────────────────────────────────────
printf '\n[2/4] history / rollback\n'
H="$(block_root history)"
REPO="$(make_git_skill "$H" demo)"
run_ok "sm add 注册（建立 tracking origin）" sm_at "$H" add "$REPO"
REG="$H/registry/skills/global/demo/SKILL.md"
SOURCE_STATE="$(sha "$REG")"

run_ok "sm install 项目级链接安装" sm_at "$H" install demo --dir "$H/proj" -a claude

printf '\n# local edit before update\n' >> "$REG"
EDITED="$(sha "$REG")"
out="$(sm_at "$H" update demo)"
assert_contains "sm update 刷新 origin" "$out" "1 updated"
assert_eq "update 用源内容覆盖本地改动" "$(sha "$REG")" "$SOURCE_STATE"

out="$(sm_at "$H" history demo --json)"
assert_contains "history 记录了改动前快照" "$out" '"id"'
ID="$(json_field "$out" id)"
case "$ID" in
  v2-*|????????????????????????????????????????????????????????????????) pass "history 返回合法快照 ID" ;;
  *) fail "history 快照 ID 非法：[$ID]" ;;
esac

out="$(sm_at "$H" rollback demo "$ID" --json)"
assert_contains "rollback 预览报 applied=false" "$out" '"applied":false'
assert_eq "rollback 预览零写入" "$(sha "$REG")" "$SOURCE_STATE"

out="$(sm_at "$H" rollback demo "$ID" --apply --json)"
assert_contains "rollback --apply 报 applied=true" "$out" '"applied":true'
assert_eq "rollback 逐字节还原改动前内容" "$(sha "$REG")" "$EDITED"
assert_eq "rollback 自身也保存旧状态（快照数 2）" "$(sm_at "$H" history demo --json | grep -o '"id"' | wc -l | tr -d ' ')" 2

# ── 3. drift（sm diff）────────────────────────────────────────────────────
printf '\n[3/4] drift（sm diff）\n'
D="$(block_root drift)"
REPO="$(make_git_skill "$D" demo)"
run_ok "sm add 注册" sm_at "$D" add "$REPO"

LINK_PROJ="$D/proj-link"
COPY_PROJ="$D/proj-copy"
run_ok "链接安装 (proj-link)" sm_at "$D" install demo --dir "$LINK_PROJ" -a claude
out="$(sm_at "$D" diff --dir "$LINK_PROJ" --json)"
assert_contains "新建链接安装状态 clean" "$out" '"status":"clean"'
run_ok "clean 项目 diff --check 退出 0" sm_at "$D" diff --dir "$LINK_PROJ" --check

rm -f "$LINK_PROJ/.claude/skills/demo"
out="$(sm_at "$D" diff --dir "$LINK_PROJ" --json)"
assert_contains "删除安装后报 missing" "$out" '"status":"missing"'
run_exit "missing 项目 diff --check 退出 1" 1 sm_at "$D" diff --dir "$LINK_PROJ" --check

run_ok "复制安装 (proj-copy)" sm_at "$D" install demo --dir "$COPY_PROJ" -a claude --copy
assert_file "复制安装产生实体副本" "$COPY_PROJ/.claude/skills/demo/SKILL.md"
printf '\n# drifted copy\n' >> "$COPY_PROJ/.claude/skills/demo/SKILL.md"
out="$(sm_at "$D" diff --dir "$COPY_PROJ" --json)"
assert_contains "改动副本后报 modified" "$out" '"status":"modified"'
assert_contains "drift 报告带期望/实际哈希" "$out" '"expected_hash"'
run_exit "modified 项目 diff --check 退出 1" 1 sm_at "$D" diff --dir "$COPY_PROJ" --check

cp "$D/registry/skills/global/demo/SKILL.md" "$COPY_PROJ/.claude/skills/demo/SKILL.md"
out="$(sm_at "$D" diff --dir "$COPY_PROJ" --json)"
assert_contains "修复副本后回到 clean" "$out" '"status":"clean"'
run_ok "修复后 diff --check 退出 0" sm_at "$D" diff --dir "$COPY_PROJ" --check

# ── 4. 迁移（sm sync，离线 bundle）────────────────────────────────────────
printf '\n[4/4] 迁移（sm sync 离线 bundle）\n'
M="$(block_root mig-src)"
TR="$(block_root mig-dst)"
REPO="$(make_git_skill "$M" demo)"
BUNDLE="$BLOCKS/bundle.json"

run_ok "源侧 sm add 注册" sm_at "$M" add "$REPO"
run_ok "源侧建 profile" sm_at "$M" profile create smoke-prof --skills demo

out="$(sm_at "$M" sync export "$BUNDLE" --skill demo --profile smoke-prof --json)"
assert_contains "sync export 预览报 applied=false" "$out" '"applied":false'
assert_no_file "sync export 预览不写文件" "$BUNDLE"

out="$(sm_at "$M" sync export "$BUNDLE" --skill demo --profile smoke-prof --apply --json)"
assert_contains "sync export --apply 报 applied=true" "$out" '"applied":true'
assert_file "bundle 落盘" "$BUNDLE"

out="$(sm_at "$TR" sync import "$BUNDLE" --json)"
assert_contains "sync import 预览报 applied=false" "$out" '"applied":false'
assert_no_file "sync import 预览不写目标" "$TR/registry/skills/global/demo"

out="$(sm_at "$TR" sync import "$BUNDLE" --apply --json)"
assert_contains "sync import --apply 报 applied=true" "$out" '"applied":true'
assert_eq "迁移后技能内容逐字节一致" "$(sha "$TR/registry/skills/global/demo/SKILL.md")" "$(sha "$M/registry/skills/global/demo/SKILL.md")"
assert_file "profile 一并迁移" "$TR/profiles/smoke-prof.json"

run_ok "目标侧可从迁移后的 registry 安装" sm_at "$TR" install demo --dir "$TR/proj" -a claude
assert_eq "迁移后再安装仍是同内容" "$(sha "$TR/proj/.claude/skills/demo/SKILL.md")" "$(sha "$M/registry/skills/global/demo/SKILL.md")"

# ── 跨盘克隆不留下 staging 残骸 ────────────────────────────────────────────
printf '\n[+] 缓存目录洁净度（跨盘 staging 不得被当成缓存）\n'
CACHE_ROOT="$M/data/sources"
if [ -d "$CACHE_ROOT" ]; then
  leftovers=$(find "$CACHE_ROOT" -maxdepth 1 -name '.staging-*' | wc -l | tr -d ' ')
  assert_eq "缓存根目录无 .staging-* 残骸" "$leftovers" 0
  out="$(sm_at "$M" cache)"
  assert_contains "sm cache 正常枚举缓存" "$out" "tracking"
  assert_not_contains "sm cache 不把 staging 当缓存" "$out" ".staging-"
else
  fail "缓存根目录不存在：$CACHE_ROOT"
fi

# ── 汇总 ──────────────────────────────────────────────────────────────────
printf '\n汇总：%d 项通过，%d 项失败\n' "$PASS" "$FAIL"
if [ "$FAIL" -ne 0 ]; then
  printf '失败项：%s\n' "$FAILED_NAMES"
  exit 1
fi
printf 'Linux 实机离线烟测通过\n'
SMOKE_RUNNER_EOF
}

# ── 执行 ──────────────────────────────────────────────────────────────────
log "Linux 实机离线烟测"
print_revision
ensure_image
prepare_binary
write_runner

log "启动一次性容器（--network none，无特权，非 root，tmpfs 工作区）"
docker create \
  --name "$CONTAINER" \
  --network none \
  --tmpfs /work:rw,mode=1777 \
  --user "$(id -u):$(id -g)" \
  --workdir /work \
  "$IMAGE" /bin/bash /runner.sh >/dev/null

docker cp "$WORKDIR/sm" "$CONTAINER:/sm" >/dev/null
docker cp "$WORKDIR/runner.sh" "$CONTAINER:/runner.sh" >/dev/null

rc=0
docker start -a "$CONTAINER" || rc=$?
if [ "$rc" -ne 0 ]; then
  printf '\n\033[31m容器运行失败（exit %s）\033[0m\n' "$rc" >&2
  exit "$rc"
fi
log "通过"
