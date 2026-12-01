#!/usr/bin/env bash
# Gondar 安装 / 部署脚本（唯一入口）
#
# 运行后选择部署形态，再走对应流程；也可用 --mode 直接指定。
#
#   sudo ./install.sh --repo=OWNER/REPO --release-key=TRUSTED_BASE64_KEY   交互选择（二进制 / Docker）
#   sudo ./install.sh --repo=OWNER/REPO --release-key=TRUSTED_BASE64_KEY --mode=binary
#   sudo ./install.sh --repo=OWNER/REPO --release-key=TRUSTED_BASE64_KEY --mode=docker --image=REGISTRY/IMAGE@sha256:TRUSTED_DIGEST
#   sudo ./install.sh --repo=OWNER/REPO --release-key=TRUSTED_BASE64_KEY --mode=binary --with-tools
#
#   先从受信源码取得并审阅本脚本，再以 root 运行；不要直接执行未验证的远端脚本。
#
# 幂等：重复执行 = 升级程序，保留数据（config.json / jwt.key / data / 数据库 / .env）。
#
# 卸载：二进制 systemctl disable --now gondar && rm -rf /opt/gondar
#       Docker   cd /opt/gondar && docker compose down -v && rm -rf /opt/gondar
set -euo pipefail

REPO="${GONDAR_RELEASE_REPO:-Pa55w0rd/Gondar}"
RELEASE_PUBLIC_KEY="${GONDAR_RELEASE_PUBLIC_KEY:-4f27YvzRXGg7+sFmONQMhZe1StUprQ71vLqg5yVtLjg=}"
INSTALL_DIR="/opt/gondar"
SERVICE="gondar"
RUN_USER="gondar"
VERSION="latest"
MODE="${MODE:-}"
WITH_TOOLS=0
VERIFY_ONLY=0
LISTEN_ADDR="${LISTEN_ADDR:-:8787}"
PROXY_ADDR="${PROXY_ADDR:-127.0.0.1:8788}"
PG_SUPER="${PG_SUPER:-postgres}"
# 安装期出网代理（apt / curl / go 下载走它）。留空 = 直连。
# 只作用于「装东西」，与运行期 Agent 的目标代理、LLM 代理互不相干。
INSTALL_PROXY="${INSTALL_PROXY:-${HTTPS_PROXY:-}}"
IMAGE="${GONDAR_IMAGE:-}"
ASSUME_YES=0
# 是否安装特权助手 gondar-hostd(提供「系统 → 宿主环境」页的一键安装)。
# 默认装;不想让 Web 端具备装包能力时用 --no-installer 关掉。
WITH_INSTALLER=1

info(){ printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok(){   printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn(){ printf '\033[33m[!]\033[0m %s\n' "$*"; }
die(){  printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

usage(){
  cat <<EOF
Gondar 安装脚本

用法: $0 [选项]

部署形态:
  --mode=binary|docker   二进制（默认，推荐）或 Docker。不给则交互选择
  --with-tools           安装系统源工具；其他工具可在宿主环境页检测后安装
  --verify-only          只下载并校验发行包，不部署或修改系统配置

通用:
  --repo=OWNER/REPO     发布仓库（默认 Pa55w0rd/Gondar，或设置 GONDAR_RELEASE_REPO）
  --release-key=BASE64  可信 Ed25519 公钥（默认本分支发行公钥，或 GONDAR_RELEASE_PUBLIC_KEY）
  --version=VER          版本，默认 latest（如 v1.3.0）
  --dir=PATH             安装目录（默认 /opt/gondar）
  --listen=ADDR          监听地址（默认 :8787）
  --proxy=ADDR           流量记录代理地址（默认 127.0.0.1:8788）
  --install-proxy=URL    安装期出网代理，如 http://10.0.0.14:7897（默认取 \$HTTPS_PROXY）
  -y, --yes              非交互，全部用默认值
  -h, --help             显示帮助

二进制形态专用:
  --user=NAME            运行用户（默认 gondar）
  --pg-super=NAME        PostgreSQL 超级用户（默认 postgres）
  --no-installer         不安装特权助手 gondar-hostd（关掉 Web 端的一键安装能力）

Docker 形态专用:
  --image=REF@sha256:...  已独立信任的固定镜像摘要，亦可设置 GONDAR_IMAGE

示例:
  sudo ./install.sh --repo=OWNER/REPO --release-key=TRUSTED_BASE64_KEY --mode=binary --with-tools
  sudo ./install.sh --repo=OWNER/REPO --release-key=TRUSTED_BASE64_KEY --mode=docker --version=v1.3.0 --image=REGISTRY/IMAGE@sha256:TRUSTED_DIGEST
  sudo ./install.sh --repo=OWNER/REPO --release-key=TRUSTED_BASE64_KEY --mode=binary --install-proxy=http://10.0.0.14:7897
EOF
}

# ── 参数 ─────────────────────────────────────────
for arg in "$@"; do
  case "$arg" in
    --mode=*)          MODE="${arg#--mode=}" ;;
    --repo=*)          REPO="${arg#--repo=}" ;;
    --release-key=*)   RELEASE_PUBLIC_KEY="${arg#--release-key=}" ;;
    --with-tools)      WITH_TOOLS=1 ;;
    --verify-only)     VERIFY_ONLY=1 ;;
    --version=*)       VERSION="${arg#--version=}" ;;
    --dir=*)           INSTALL_DIR="${arg#--dir=}" ;;
    --listen=*)        LISTEN_ADDR="${arg#--listen=}" ;;
    --proxy=*)         PROXY_ADDR="${arg#--proxy=}" ;;
    --install-proxy=*) INSTALL_PROXY="${arg#--install-proxy=}" ;;
    --user=*)          RUN_USER="${arg#--user=}" ;;
    --pg-super=*)      PG_SUPER="${arg#--pg-super=}" ;;
    --image=*)         IMAGE="${arg#--image=}" ;;
    --no-installer)    WITH_INSTALLER=0 ;;
    -y|--yes)          ASSUME_YES=1 ;;
    -h|--help)         usage; exit 0 ;;
    *) die "未知参数: $arg（用 --help 查看帮助）" ;;
  esac
done

[[ "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || die "请先用 --repo=OWNER/REPO 或 GONDAR_RELEASE_REPO 指定自己的 Gondar 发布仓库；本地构建请使用 build.sh。"
[[ "$RELEASE_PUBLIC_KEY" =~ ^[A-Za-z0-9+/]{43}=$ ]] || die "必须通过 --release-key 或 GONDAR_RELEASE_PUBLIC_KEY 配置已信任的发行公钥，不能从待验证的下载中自动接受公钥。"

# ── 前置检查 ─────────────────────────────────────
[ "$(uname -s)" = "Linux" ] || die "仅支持 Linux"
[ "$VERIFY_ONLY" = "1" ] || [ "$(id -u)" = "0" ] || die "请用 root/sudo 运行"

ARCH="$(uname -m)"
case "$ARCH" in
  x86_64)  PKG_ARCH="linux-amd64" ;;
  aarch64) PKG_ARCH="linux-arm64" ;;
  *) die "不支持的架构: $ARCH（支持 x86_64/aarch64）" ;;
esac

# curl 是两种形态的公共依赖
if ! command -v curl >/dev/null 2>&1; then
  [ "$VERIFY_ONLY" != "1" ] || die "只校验模式需要预先安装 curl，不会自动安装系统软件包"
  command -v apt-get >/dev/null 2>&1 && { apt-get update -qq || true; apt-get install -y curl >/dev/null || true; }
  command -v dnf >/dev/null 2>&1 && dnf install -y curl >/dev/null || true
fi
command -v curl >/dev/null 2>&1 || die "curl 安装失败，请手动安装"
command -v openssl >/dev/null 2>&1 || die "需要支持 Ed25519 的 OpenSSL 以验证发行签名，请先用系统包管理器安装。"

# ── 出网代理：交互式配置 + 自动验证 ────────────────
#
# 为什么交互式：装机最常卡住的就是「这台机器连不上 GitHub / apt 源」。
# 让用户现场填一个标准格式的代理（http / https / socks5 / socks5h），
# 脚本自己验证通不通，验证过了再走流程——比让人事后自己去翻日志找
# "curl: (7) Failed to connect" 快得多。
#
# 填了代理后所有出网路径统一走它：apt / curl / npm / git / pip / go install。
# 验证不过时可以选择重填或跳过（跳过=直连，后面该失败的会失败）。
normalize_proxy(){
  local p="$1"
  p="$(printf '%s' "$p" | tr -d ' \t"'"'"'' | sed 's|/*$||')"
  [ -z "$p" ] && return 0
  # 裸 host:port → 默认按 http 处理（绝大多数本地代理是 http 混合端口）
  case "$p" in
    *://*) : ;;
    *) p="http://$p" ;;
  esac
  printf '%s' "$p"
}

# proxy_scheme_ok 校验协议：只有 http/https/socks5/socks5h 有效。
proxy_scheme_ok(){
  case "$1" in
    http://*|https://*|socks5://*|socks5h://*) return 0 ;;
    *) return 1 ;;
  esac
}

# proxy_has_hostport 校验 host:port 齐全。
proxy_has_hostport(){
  local rest="${1#*://}"
  rest="${rest%%/*}"
  case "$rest" in
    *@*) rest="${rest#*@}" ;;
  esac
  case "$rest" in
    *:*) [ -n "${rest%%:*}" ] && [ -n "${rest##*:}" ] ;;
    *) return 1 ;;
  esac
}

# proxy_curl_args 按协议拼出 curl 的代理参数。
# socks5:// 这种 URL 形式 curl 的 -x 不认（会报 "unsupported protocol
# scheme"），它要的是 --socks5-hostname host:port。硬塞 URL 的表现是
# 「填了 socks 代理但所有下载都失败」，而报错完全指不到真因。
#
# --socks5-hostname vs --socks5：前者把域名也交给代理解析（= socks5h），
# 后者在本地解析 DNS。国内环境里本地 DNS 常常解析不了境外域名，所以用前者。
proxy_curl_args(){
  local p="$1"
  case "$p" in
    socks5://*|socks5h://*)
      local _p="${p#*://}" _auth=""
      case "$_p" in
        *@*) _auth="${_p%%@*}"; _p="${_p#*@}" ;;
      esac
      _p="${_p%%/*}"
      printf '%s\n' --socks5-hostname "$_p"
      [ -n "$_auth" ] && printf '%s\n' --socks5-basic -U "$_auth"
      ;;
    *)
      printf '%s\n' -x "$p"
      ;;
  esac
}

# verify_proxy 拿代理真的发一个请求验证可用性。
# 用 GitHub API 做靶子：装机流程本来就要访问它，验证与用途一致。
verify_proxy(){
  local p="$1"
  local -a pargs=()
  while IFS= read -r line; do pargs+=("$line"); done < <(proxy_curl_args "$p")
  local code
  code="$(curl -fsSL "${pargs[@]}" -o /dev/null -w '%{http_code}' \
        --connect-timeout 8 --max-time 20 \
        https://api.github.com/repos/projectdiscovery/nuclei/releases/latest 2>/dev/null)" || code="000"
  case "$code" in
    200|301|302|403) return 0 ;;   # 403 = GitHub 限流，链路是通的
    *) return 1 ;;
  esac
}

# configure_proxy 交互式询问 + 规范化。
# 只做「问」与「格式校验」，验证单独放在 CURL 构造之后（verify_proxy 需要
# 按协议拼 curl 参数，而那依赖 INSTALL_PROXY 已定型）。
#
# 显式给了 --install-proxy 也走同一套校验：填错协议/端口是最常见的失败原因。
configure_proxy(){
  if [ -n "$INSTALL_PROXY" ]; then
    INSTALL_PROXY="$(normalize_proxy "$INSTALL_PROXY")"
    if ! proxy_scheme_ok "$INSTALL_PROXY"; then
      die "代理协议不支持: $INSTALL_PROXY（支持 http/https/socks5/socks5h）"
    fi
    if ! proxy_has_hostport "$INSTALL_PROXY"; then
      die "代理缺少 host:port: $INSTALL_PROXY"
    fi
    return 0
  fi

  # 非交互场景不打扰：直连。
  [ "$ASSUME_YES" = "1" ] && return 0
  [ ! -t 0 ] && return 0

  printf '\n'
  printf '是否配置出网代理？\n'
  printf '  装机要访问 apt 源 / GitHub / npm / pypi；直连不通时在这里填一个代理最省事。\n'
  printf '  支持格式：http://host:port 、https://host:port 、socks5://host:port 、socks5h://host:port\n'
  printf '  带认证：http://user:pass@host:port ；留空 = 直连\n'
  printf '代理地址（留空直连）: '
  local ans=""
  read -r ans || ans=""
  ans="$(printf '%s' "$ans" | tr -d ' \t"'"'"'')"
  [ -z "$ans" ] && { info "使用直连"; return 0; }

  ans="$(normalize_proxy "$ans")"
  if ! proxy_scheme_ok "$ans"; then
    warn "协议不支持: $ans"
    warn "支持 http/https/socks5/socks5h"
    return 0
  fi
  if ! proxy_has_hostport "$ans"; then
    warn "缺少 host:port: $ans"
    return 0
  fi
  INSTALL_PROXY="$ans"
  return 0
}

configure_proxy

# ── curl 的代理参数：按协议分发 ───────────────────
#
# curl 不接受 socks5:// 这种 URL 形式的 -x（会报 "unsupported protocol
# scheme"），它要的是 --socks5-hostname host:port。照 URL 形式硬塞进去的
# 表现是「填了 socks 代理但所有下载都失败」，而报错完全指不到真因。
#
# --socks5-hostname vs --socks5：前者把域名也交给代理解析（= socks5h），
# 后者在本地解析 DNS。国内环境里本地 DNS 常常解析不了境外域名，所以用前者。
# --retry-all-errors：不加它，curl 的 --retry **只重试瞬时错误**（超时/429/5xx），
# SSL 中断（SSL_read: unexpected eof）这类传输错误直接失败——实测 2026-10-22
# 在一台真实服务器上经代理下载 17MB 发行包时，连接被切断后 curl 立刻放弃，
# 重试参数形同虚设。
#
# --retry-delay：重试之间退避，避免连着打同一个不稳的出口。
CURL=(curl -fsSL --retry 5 --retry-all-errors --retry-delay 3 --retry-max-time 1800)
if [ -n "$INSTALL_PROXY" ]; then
  while IFS= read -r _parg; do
    [ -n "$_parg" ] && CURL+=("$_parg")
  done < <(proxy_curl_args "$INSTALL_PROXY")
  info "安装期使用代理: $INSTALL_PROXY"

  # 代理必须验证过才能往下走：装机流程后面全靠它拉 GitHub 资产，
  # 代理不通时每一处下载都会失败并刷一堆看不懂的报错。
  printf '验证代理 ... '
  if verify_proxy "$INSTALL_PROXY"; then
    ok "代理可用"
  else
    printf '\n'
    warn "代理验证失败（GitHub API 不可达）"
    if [ "$ASSUME_YES" = "1" ] || [ ! -t 0 ]; then
      die "代理不可用，中止安装（用 --install-proxy= 修正，或不传该参数走直连）"
    fi
    printf '仍然使用这个代理继续？(y/N) '
    local _ans=""; read -r _ans || _ans=""
    case "$_ans" in
      y|Y|yes|YES) : ;;
      *) die "已中止" ;;
    esac
  fi
fi

# 统一代理环境：git / npm / go / pip 这类工具只认 HTTP_PROXY/HTTPS_PROXY/
# ALL_PROXY，不认 curl 的 -x。导出后它们自动走同一个代理。
# socks5 用 ALL_PROXY（curl 那条路已单独处理，ALL_PROXY 给 git/npm 用）。
if [ -n "$INSTALL_PROXY" ]; then
  case "$INSTALL_PROXY" in
    socks5://*|socks5h://*)
      export ALL_PROXY="$INSTALL_PROXY"
      export all_proxy="$INSTALL_PROXY"
      ;;
    *)
      export HTTP_PROXY="$INSTALL_PROXY"  HTTPS_PROXY="$INSTALL_PROXY"
      export http_proxy="$INSTALL_PROXY"  https_proxy="$INSTALL_PROXY"
      ;;
  esac
  export NO_PROXY="localhost,127.0.0.1,::1"
  export no_proxy="$NO_PROXY"
fi

# systemd 单元里的代理环境行。hostd 是独立进程，不共享主服务环境，
# 所以主服务与 hostd 两个单元都要带这一行。
INSTALL_PROXY_ENV=""
if [ -n "$INSTALL_PROXY" ]; then
  case "$INSTALL_PROXY" in
    socks5://*|socks5h://*)
      INSTALL_PROXY_ENV="Environment=ALL_PROXY=${INSTALL_PROXY}"
      ;;
    *)
      INSTALL_PROXY_ENV="Environment=HTTP_PROXY=${INSTALL_PROXY}
Environment=HTTPS_PROXY=${INSTALL_PROXY}"
      ;;
  esac
fi

# ── 选择部署形态 ─────────────────────────────────
choose_mode(){
  if [ -n "$MODE" ]; then
    case "$MODE" in binary|docker) return ;; *) die "--mode 只能是 binary 或 docker"; esac
  fi
  if [ "$ASSUME_YES" = "1" ] || [ ! -t 0 ]; then
    MODE="binary"
    info "非交互模式，默认使用二进制部署（--mode 可显式指定）"
    return
  fi
  printf '\n请选择部署形态：\n'
  printf '  1) 二进制部署（推荐）  单文件 + systemd + 系统 PostgreSQL，运行时零依赖\n'
  printf '  2) Docker 部署         容器编排，工具随镜像固定\n'
  printf '选择 [1]: '
  local pick=""
  read -r -t 60 pick || true
  case "${pick:-1}" in
    2|docker|D) MODE="docker" ;;
    *)          MODE="binary" ;;
  esac
  printf '\n'
}

choose_mode
ok "部署形态: $MODE  目标目录: $INSTALL_DIR"

# ── 解析版本 ─────────────────────────────────────
resolve_version(){
  # 注意：这里不能写成 `[ "$VERSION" = latest ] || return`——测试为假时 return 会带着
  # 测试的退出码 1 返回，set -e 会当场终止脚本。显式指定 --version 的调用必踩。
  if [ "$VERSION" != "latest" ]; then
    [[ "$VERSION" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "版本号必须是 v0.1.0 这样的正式版本"
    VERSION="v${VERSION#v}"
    return 0
  fi
  VERSION="$("${CURL[@]}" --retry 0 --max-time 15 --max-filesize 4194304 "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null \
    | grep -oE '"tag_name": *"[^"]+"' | head -1 | cut -d'"' -f4)" || VERSION=""
  if [ -z "$VERSION" ]; then
    local landing prefix="https://github.com/$REPO/releases/tag/"
    landing="$("${CURL[@]}" --retry 1 --max-time 20 --proto '=https' --proto-redir '=https' -I -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest")" \
      || die "无法获取官方发行页（可显式指定 --version=v0.1.0 或检查安装代理）"
    case "$landing" in
      "$prefix"*) VERSION="${landing#"$prefix"}" ;;
      *) die "官方发行页重定向离开指定仓库，拒绝选择版本" ;;
    esac
  fi
  [[ "$VERSION" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "官方发行页未返回有效正式版本号"
}

# ── 下载并校验 Release 包（两种形态都要：二进制用程序，Docker 用 skills）──
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fetch_release(){
  resolve_version
  ok "目标版本: $VERSION"
  local zip="gondar-${VERSION#v}-${PKG_ARCH}.zip"
  info "下载 $zip"
  # 用原名落盘：SHA256SUMS 里写的就是这个名字，改名保存会让 sha256sum -c 找不到文件。
  #
  # -C - 是断点续传：17MB 的包经不稳的出口传输时断线是常态，续传比重下省时间
  # （实测一次安装因 SSL 中断白等了 40 分钟）。
  #
  # 下载失败必须在这里 die：原来不判就往下走，最后报「解压失败（需要 unzip）」
  # ——把网络问题误导成包损坏，用户会去查错方向。
  "${CURL[@]}" --proto '=https' --proto-redir '=https' --max-filesize 536870912 "https://github.com/$REPO/releases/download/$VERSION/$zip" -C - -o "$TMP/$zip" \
    || die "下载 $zip 失败（网络不通？代理不稳？可用 --install-proxy 指定代理）"

  # SHA256SUMS 是供应链校验的凭据：取不到就**没有校验**，此时继续装等于
  # 接受未经校验的二进制。原来只 warn 然后跳过校验——那是硬伤。
  "${CURL[@]}" --proto '=https' --proto-redir '=https' --max-filesize 1048576 "https://github.com/$REPO/releases/download/$VERSION/SHA256SUMS" -o "$TMP/SHA256SUMS" \
    || die "取不到 SHA256SUMS，无法校验 $zip（拒绝安装未经校验的二进制；可重试或用 --install-proxy 换出口）"
  "${CURL[@]}" --proto '=https' --proto-redir '=https' --max-filesize 512 "https://github.com/$REPO/releases/download/$VERSION/SHA256SUMS.sig" -o "$TMP/SHA256SUMS.sig" \
    || die "取不到发行签名，拒绝安装"
  printf '%s' "$RELEASE_PUBLIC_KEY" | base64 -d > "$TMP/trusted-key.raw" || die "发行公钥解码失败"
  [ "$(wc -c < "$TMP/trusted-key.raw")" -eq 32 ] || die "发行公钥长度错误"
  { printf '\060\052\060\005\006\003\053\145\160\003\041\000'; cat "$TMP/trusted-key.raw"; } > "$TMP/trusted-key.der"
  base64 -d "$TMP/SHA256SUMS.sig" > "$TMP/signature.raw" || die "发行签名格式错误"
  [ "$(wc -c < "$TMP/signature.raw")" -eq 64 ] || die "发行签名长度错误"
  openssl pkeyutl -verify -rawin -pubin -keyform DER -inkey "$TMP/trusted-key.der" -in "$TMP/SHA256SUMS" -sigfile "$TMP/signature.raw" >/dev/null \
    || die "发行签名未通过可信公钥验证，拒绝安装"
  ( cd "$TMP" && awk -v name="$zip" 'NF == 2 && ($2 == name || $2 == "*" name) { print; found++ } END { if (found != 1) exit 1 }' SHA256SUMS | sha256sum -c - ) || die "SHA256 校验失败"
  ok "可信发行签名与归档 SHA256 校验通过"

  unzip -oq "$TMP/$zip" -d "$TMP/unpack" || die "解压失败（需要 unzip）"
}

# ══════════════════════════════════════════════════
# 二进制部署
# ══════════════════════════════════════════════════
deploy_binary(){
  command -v systemctl >/dev/null 2>&1 || die "未检测到 systemd"
  command -v unzip   >/dev/null 2>&1 || { apt-get install -y unzip >/dev/null 2>&1 || dnf install -y unzip >/dev/null 2>&1 || die "需要 unzip"; }

  fetch_release
  local src="$TMP/unpack/gondar-${VERSION#v}-${PKG_ARCH}"
  [ -d "$src" ] || die "发行包结构异常: 找不到 $src"

  mkdir -p "$INSTALL_DIR"
  # 程序/skills 覆盖；config.json / jwt.key / data 不在 zip 里，天然不被动
  # 二进制不能直接 cp 覆盖正在运行的进程（Linux 报 ETXTBSY "Text file busy"），
  # 先落到同目录临时名再 rename——rename 对运行中的可执行文件是合法的。
  # 这一步之前漏了，导致「重跑 install.sh 即升级」在服务运行状态下必然失败。
  for b in gondar gondar-hostd gondar-maint; do
    [ -f "$src/$b" ] || continue
    cp "$src/$b" "$INSTALL_DIR/.$b.new"
    chmod +x "$INSTALL_DIR/.$b.new"
    mv -f "$INSTALL_DIR/.$b.new" "$INSTALL_DIR/$b"
  done
  # 其余文件（skills / README / start.sh / config.example.json）直接覆盖
  for f in "$src"/*; do
    base="$(basename "$f")"
    case "$base" in gondar|gondar-hostd|gondar-maint) continue ;; esac
    cp -r "$f" "$INSTALL_DIR/"
  done
  chmod +x "$INSTALL_DIR/start.sh"
  ok "程序就绪: $INSTALL_DIR/gondar"

  # 运行用户
  if ! id "$RUN_USER" >/dev/null 2>&1; then
    useradd --system --home "$INSTALL_DIR" --shell /usr/sbin/nologin "$RUN_USER"
    ok "已创建系统用户 $RUN_USER"
  fi
  chown -R "$RUN_USER:$RUN_USER" "$INSTALL_DIR"

  # PostgreSQL + config.json（仅首次）
  if [ ! -f "$INSTALL_DIR/config.json" ]; then
    info "配置 PostgreSQL..."
    if ! command -v psql >/dev/null 2>&1; then
      # 这处 apt 必须走代理：apt 源在国内机器上常常要代理才拉得到，
      # 而 postgres 是硬依赖，装不上整条流程就断了。
      if command -v apt-get >/dev/null 2>&1; then
        local PP=()
        [ -n "$INSTALL_PROXY" ] && PP=(-o "Acquire::http::Proxy=$INSTALL_PROXY" -o "Acquire::https::Proxy=$INSTALL_PROXY")
        apt-get "${PP[@]}" update -qq && apt-get "${PP[@]}" install -y postgresql
      elif command -v dnf >/dev/null 2>&1; then
        # dnf --setopt=proxy="" 会被当成"代理指向空地址"而不是"不设代理"，
        # 所以只在确实有代理时才加这个参数。
        local DP=()
        [ -n "$INSTALL_PROXY" ] && DP=(--setopt=proxy="$INSTALL_PROXY")
        dnf "${DP[@]}" install -y postgresql-server && postgresql-setup --initdb
      else
        die "未识别的包管理器，请手动安装 PostgreSQL"
      fi
      systemctl enable --now postgresql
    fi
    systemctl is-active --quiet postgresql || systemctl start postgresql
    local DB_PASS
    DB_PASS="$(head -c 18 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24)"
    # 角色已存在时**必须同步密码**，不能只跳过。
    #
    # 踩过的坑（2026-10-22 真实安装）：机器上残留了旧的 gondar 角色（重装 /
    # 换端口 / 忘了删角色），脚本走「角色已存在 → 跳过创建」这条分支，
    # 于是 config.json 里写的是**新生成**的密码，而库里的角色还是**旧密码**
    # → 服务起来就反复 SASL 认证失败退出，而报错完全指不到真因。
    #
    # 同步密码是安全的：config.json 由本脚本独占写入（不覆盖已有安装），
    # 密码以它为准。角色已存在但 config.json 也在时，install.sh 根本不会
    # 走到这里（见上面的「仅首次」判断），所以不会误改既有安装的密码。
    if sudo -u "$PG_SUPER" psql -tAc "SELECT 1 FROM pg_roles WHERE rolname='gondar'" | grep -q 1; then
      info "数据库角色 gondar 已存在，同步密码"
      sudo -u "$PG_SUPER" psql -c "ALTER ROLE gondar LOGIN PASSWORD '$DB_PASS'" >/dev/null
    else
      sudo -u "$PG_SUPER" psql -c "CREATE ROLE gondar LOGIN PASSWORD '$DB_PASS'"
    fi
    sudo -u "$PG_SUPER" psql -tAc "SELECT 1 FROM pg_database WHERE datname='gondar'" | grep -q 1 \
      || sudo -u "$PG_SUPER" createdb -O gondar gondar
    cat > "$INSTALL_DIR/config.json" <<JSON
{
  "database": {
    "host": "127.0.0.1",
    "port": 5432,
    "user": "gondar",
    "password": "$DB_PASS",
    "dbname": "gondar",
    "sslmode": "disable"
  }
}
JSON
    chown "$RUN_USER:$RUN_USER" "$INSTALL_DIR/config.json"
    chmod 600 "$INSTALL_DIR/config.json"
    ok "数据库 gondar 就绪（密码已写入 config.json，权限 600）"
  else
    ok "沿用既有 config.json（升级不覆盖）"
  fi

  # systemd 单元（加固版：够安全，但不再打断渗透工具）
  #
  # ProtectSystem=strict 必须配 ReadWritePaths，否则整个文件系统只读、服务写不了自己的
  # data 目录：流量索引(SQLite)、任务产物、证据、transcripts 会全部静默失败（日志刷
  # "attempt to write a readonly database"），页面「一键更新」也换不动二进制。
  #
  # 下面这组指令是逐条实测出来的，改动前请先读注释——这里踩过的坑都是"配上了但工具跑不了"：
  #   - MemoryDenyWriteExecute=true 会让 nuclei 启动即 panic（Go 的 sonic 加载器要做
  #     mprotect(PROT_EXEC)）。硬化收益远小于"扫描器不能用"，故不设。
  #   - 缺 CAP_NET_RAW 时 masscan 报 "PF_PACKET sockets not supported"、nmap -sS 报
  #     "requires root privileges"，agent 只能退回 -sT connect 扫描；RestrictAddressFamilies
  #     里也必须放行 AF_PACKET，否则连 raw socket 都建不出来。
  #   - 指令名是 SystemCallErrorNumber。写成不存在的 SystemCallErrorAction 时 systemd
  #     只会静默忽略（日志一行 "Unknown key ... ignoring"），超纲系统调用走默认动作
  #     SIGSYS 直接杀进程，而不是这里要的"干净拒绝"。
  #   - Environment=HOME 指到安装目录：ProtectHome + 家目录不可写会让 nuclei 的模板/缓存
  #     目录(~/nuclei-templates 等)写不进去。
  # 注：--dir 若指向 /home 或 /root 底下，ProtectHome=true 会把它整个藏起来，需自行去掉该项。
  cat > "/etc/systemd/system/${SERVICE}.service" <<UNIT
[Unit]
Description=Gondar - AI Autonomous Penetration Testing System
Documentation=https://github.com/${REPO}
After=network-online.target postgresql.service
Wants=network-online.target postgresql.service
# 反复失败要能被 systemd 判为 failed，而不是无限重启。
#
# start.sh 自己也有崩溃次数上限（连续 5 次异常退出就放弃自拉起并非 0 退出），
# 但那只是第一道防线：systemd 的 Restart=always 会立刻再拉起 start.sh，
# 于是又变成「status 显示 active (running)、实际全挂」的状态（start.sh 活着，
# gondar 本体在崩）。这里的 StartLimit 是第二道：达到上限后单元真正进入
# failed，运维一眼能看出服务是坏的，而不是被「running」骗过去。
StartLimitIntervalSec=300
StartLimitBurst=5

[Service]
Type=simple
User=${RUN_USER}
WorkingDirectory=${INSTALL_DIR}
Environment=HOME=${INSTALL_DIR}
ExecStart=${INSTALL_DIR}/start.sh -addr ${LISTEN_ADDR} -proxy ${PROXY_ADDR}
# 装机代理：宿主环境页的「一键安装」和后台情报同步用。hostd 是独立进程，
# 不共享主服务环境，所以它自己的单元也要带（见下方 hostd 单元）。
${INSTALL_PROXY_ENV}
Restart=always
RestartSec=5
# 安全加固
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ReadWritePaths=${INSTALL_DIR}
ProtectHome=true
ProtectControlGroups=true
ProtectKernelModules=true
ProtectKernelTunables=true
RestrictNamespaces=true
RestrictRealtime=true
LockPersonality=true
# AF_PACKET/AF_NETLINK：masscan 与 nmap 的原始套接字要它们
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_PACKET AF_NETLINK
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
# 不是 root，但给足原始套接字能力：masscan / ping / AF_PACKET 直接用；nmap 按 euid 判断，
# 特权扫描需 --privileged（提示词里已写明）。CAP_NET_BIND_SERVICE 供 --listen 用低位端口。
# 注：加了能力就不该再加 NoNewPrivileges 之外的提权面；这三项是渗透扫描的最小集。
CapabilityBoundingSet=CAP_NET_RAW CAP_NET_ADMIN CAP_NET_BIND_SERVICE
AmbientCapabilities=CAP_NET_RAW CAP_NET_ADMIN CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable "$SERVICE" 2>/dev/null || true
  # 升级场景下服务可能已经在跑：enable --now 不会重启它，必须显式 restart
  # 才会用上新换的二进制。
  systemctl restart "$SERVICE"
  ok "systemd 服务已启动（${SERVICE}）"

  if [ "$WITH_INSTALLER" = "1" ]; then install_hostd; fi
}

# ── 把代理写进运行期设置 ─────────────────────────
# 装机时代理只作用于脚本自身；Web「系统 → 宿主环境」页的「一键安装」和
# 后台的情报同步走的是数据库里的 install_proxy 设置。两者不联动的话，
# 用户装完机器后还得再手填一遍代理——正是用户说的「所有该走代理的就走代理」。
#
# 走数据库而不是 HTTP API：设置接口要 JWT，而管理员密码是用户首次访问
# 时自己设的，install.sh 拿不到。settings 表结构简单（key/value），
# 直接 UPSERT 最省事。
persist_install_proxy(){
  [ -n "$INSTALL_PROXY" ] || return 0
  [ -f "$INSTALL_DIR/config.json" ] || { warn "找不到 config.json，跳过写入运行期代理"; return 0; }
  command -v psql >/dev/null 2>&1 || { warn "没有 psql，跳过写入运行期代理"; return 0; }

  # 整个写入过程交给 Python 完成——不用 bash 变量在中间传递连接参数。
  #
  # 之前拆成两步（bash eval 读 config.json → 再传给 psql）踩了两个坑：
  #   1. `eval "$(python3 ... <<'HEREDOC' ... HEREDOC
  #      )"` 这种「heredoc 套在 $() 里」的写法，heredoc 体与命令替换的边界
  #      在 bash 里很难伺候——实测 eval 静默失败、db_pass 变空串，于是
  #      psql 连不上、整个写入失败而外层只看到「写入失败」。
  #   2. psql 的 `:'proxy'` 变量替换在 `-c` 参数里**不生效**（那是 -f 读文件
  #      或交互式会话才有的路径），会报 "syntax error at or near :"。
  # 现在：Python 读 config.json 取连接参数、拼好并转义 SQL、调用 psql。
  if python3 - "$INSTALL_DIR/config.json" "$INSTALL_PROXY" <<'PYEOF'
import json, os, subprocess, sys

cfg_path, proxy = sys.argv[1], sys.argv[2]
try:
    d = json.load(open(cfg_path)).get("database", {}) or {}
except Exception:
    d = {}
host = str(d.get("host") or "127.0.0.1")
port = str(d.get("port") or 5432)
user = str(d.get("user") or "gondar")
dbname = str(d.get("dbname") or "gondar")
password = str(d.get("password") or "")

# SQL 字符串字面量转义:单引号翻倍。代理地址已过 URL 校验(仅 http/https/socks5
# 且必须带 host:port),不含控制字符。
lit = "'" + proxy.replace("'", "''") + "'"
sql = ("INSERT INTO settings(key, value) VALUES ('install_proxy', %s) "
       "ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()" % lit)

env = dict(os.environ)
if password:
    env["PGPASSWORD"] = password
p = subprocess.run(
    ["psql", "-h", host, "-p", port, "-U", user, "-d", dbname,
     "-v", "ON_ERROR_STOP=1", "-c", sql],
    env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
)
sys.exit(p.returncode)
PYEOF
  then
    ok "运行期装机代理已写入（宿主环境页的一键安装会沿用）"
  else
    warn "写入运行期装机代理失败，可在 Web「系统 → 宿主环境」页手动填一次"
  fi
}

# ── 特权安装助手 gondar-hostd ─────────────────────
# 主服务单元带 NoNewPrivileges + ProtectSystem=strict,进程无法提权、/usr 只读,
# 所以「一键安装」做不了——必须在外面用一个 root 助手。它只监听一个 Unix socket,
# 且只认 hosttools 里的白名单工具 id,不接受自由命令。
install_hostd(){
  if [ ! -f "$INSTALL_DIR/gondar-hostd" ]; then
    warn "发行包里没有 gondar-hostd（旧版本包），跳过；体检仍可用，一键安装不可用"
    return 0
  fi
  # 同上：目标可能是正在运行的助手，先落临时名再 rename 避免 ETXTBSY。
  install -m 0755 "$INSTALL_DIR/gondar-hostd" /usr/local/bin/.gondar-hostd.new
  mv -f /usr/local/bin/.gondar-hostd.new /usr/local/bin/gondar-hostd
  cat > "/etc/systemd/system/${SERVICE}-hostd.service" <<UNIT
[Unit]
Description=Gondar host tool installer (privileged helper)
Documentation=https://github.com/${REPO}
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=root
ExecStart=/usr/local/bin/gondar-hostd -socket /run/gondar/hostd.sock -socket-group ${RUN_USER}
${INSTALL_PROXY_ENV}
Restart=always
RestartSec=5
# /run/gondar 由 systemd 建好并随停止清理;socket 本身被助手下调成 0660 root:${RUN_USER}
RuntimeDirectory=gondar
RuntimeDirectoryMode=0755
# 助手要调 apt/dnf、写 /usr/local/bin,所以不能像主服务那样把根挂成只读。
#
# 这里**刻意不设 NoNewPrivileges**:实测它会连带把 CAP_SETUID/CAP_SETGID 从进程的
# 有效能力集里摘掉(CapEff 末位由 ff 变 7f),而 apt 下载时要降权到 _apt 用户,
# 于是必然报 "seteuid 42 failed - Operation not permitted",所有 apt 类工具都装不上。
# 助手的真实安全边界是「socket 权限 + 代码里的工具白名单」,不是这条开关。
#
# CapabilityBoundingSet 显式列出 apt/dpkg/维护脚本需要的项(顺带挡掉 CAP_SYS_ADMIN、
# CAP_SYS_PTRACE、CAP_NET_ADMIN 等安装用不到的)。若将来某个包的 postinst 需要更多,
# 按报错往里加即可。
PrivateTmp=true
ProtectHome=true
ProtectClock=true
ProtectHostname=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictNamespaces=true
RestrictRealtime=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
LockPersonality=true
# 刻意不设 SystemCallFilter：助手要以 root 调 apt/dpkg，而 dpkg 会执行包自带的任意
# 维护脚本，白名单永远赶不上它们的实际需要，一旦超纲就是 SIGSYS 硬杀——装到一半被
# 杀比安装报错更难排查。助手的真实安全边界是 socket 权限 + 代码里的工具白名单。
CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_DAC_READ_SEARCH CAP_FOWNER CAP_FSETID CAP_KILL CAP_SETGID CAP_SETUID CAP_SETPCAP CAP_NET_BIND_SERVICE CAP_NET_RAW CAP_SYS_CHROOT CAP_MKNOD CAP_AUDIT_WRITE CAP_SETFCAP
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable "${SERVICE}-hostd" 2>/dev/null || true
  # 同主服务：已在跑时要显式 restart 才会换成新装的二进制。
  systemctl restart "${SERVICE}-hostd"
  ok "安装助手已启动（${SERVICE}-hostd）→ socket /run/gondar/hostd.sock"
}

# ══════════════════════════════════════════════════
# Docker 部署
# ══════════════════════════════════════════════════
deploy_docker(){
  [[ "$IMAGE" =~ ^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-fA-F]{64}$ ]] \
    || die "Docker 部署必须显式给 --image=REGISTRY/IMAGE@sha256:已独立信任的摘要；发行包签名不能验证一个可变镜像标签。"
  command -v docker >/dev/null 2>&1 || die "未检测到 docker（安装见 https://docs.docker.com/engine/install/）"
  docker compose version >/dev/null 2>&1 || die "未检测到 docker compose 插件（安装 docker-compose-plugin）"
  docker info >/dev/null 2>&1 || die "Docker 守护进程未运行（systemctl start docker）"
  command -v unzip >/dev/null 2>&1 || { apt-get install -y unzip >/dev/null 2>&1 || dnf install -y unzip >/dev/null 2>&1 || die "需要 unzip"; }

  # skills 要挂进容器：空目录挂载会覆盖镜像内置的 /app/skills，所以先从发行包取一份
  fetch_release
  local src="$TMP/unpack/gondar-${VERSION#v}-${PKG_ARCH}"
  mkdir -p "$INSTALL_DIR/data" "$INSTALL_DIR/skills"
  if [ ! -f "$INSTALL_DIR/skills/.keep" ] && [ -z "$(ls -A "$INSTALL_DIR/skills" 2>/dev/null)" ]; then
    [ -d "$src/skills" ] && cp -r "$src/skills/." "$INSTALL_DIR/skills/"
  fi
  touch "$INSTALL_DIR/skills/.keep"

  # .env（首次生成随机 PG 密码；升级不覆盖）
  if [ ! -f "$INSTALL_DIR/.env" ]; then
    local PG_PASS
    PG_PASS="$(head -c 18 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24)"
    cat > "$INSTALL_DIR/.env" <<ENV
POSTGRES_USER=gondar
POSTGRES_PASSWORD=$PG_PASS
POSTGRES_DB=gondar
GONDAR_IMAGE_REF=$IMAGE
GONDAR_INSTALL_PROXY=$INSTALL_PROXY
ENV
    chmod 600 "$INSTALL_DIR/.env"
    ok "已生成 $INSTALL_DIR/.env（含随机数据库密码，权限 600）"
  else
    ok "沿用既有 .env（升级不覆盖）"
    # 只替换已明确指定并锁定摘要的镜像引用，不改数据库密钥。
    if grep -q '^GONDAR_IMAGE_REF=' "$INSTALL_DIR/.env"; then
      sed -i "s|^GONDAR_IMAGE_REF=.*|GONDAR_IMAGE_REF=$IMAGE|" "$INSTALL_DIR/.env"
    else
      printf 'GONDAR_IMAGE_REF=%s\n' "$IMAGE" >> "$INSTALL_DIR/.env"
    fi
    # 但代理要跟着本次安装走：它不是"首次生成"的密钥，升级时也该同步，
    # 否则用户改了代理后重跑安装，旧 .env 里的旧代理还在生效。
    if [ -n "$INSTALL_PROXY" ]; then
      if grep -q '^GONDAR_INSTALL_PROXY=' "$INSTALL_DIR/.env"; then
        sed -i "s|^GONDAR_INSTALL_PROXY=.*|GONDAR_INSTALL_PROXY=$INSTALL_PROXY|" "$INSTALL_DIR/.env"
      else
        printf 'GONDAR_INSTALL_PROXY=%s\n' "$INSTALL_PROXY" >> "$INSTALL_DIR/.env"
      fi
      ok "已同步 .env 里的装机代理"
    fi
  fi

  local PORT="${LISTEN_ADDR##*:}" PROXY_PORT="${PROXY_ADDR##*:}"
  cat > "$INSTALL_DIR/docker-compose.yml" <<COMPOSE
# 由 install.sh 生成。数据在 ./data，skills 在 ./skills，数据库在卷 pgdata。
services:
  postgres:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: \${POSTGRES_USER:-gondar}
      POSTGRES_PASSWORD: \${POSTGRES_PASSWORD:?请在 .env 设置 POSTGRES_PASSWORD}
      POSTGRES_DB: \${POSTGRES_DB:-gondar}
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U \${POSTGRES_USER:-gondar} -d \${POSTGRES_DB:-gondar}"]
      interval: 5s
      timeout: 3s
      retries: 10
    restart: unless-stopped

  gondar:
    image: \${GONDAR_IMAGE_REF:?请配置已信任的完整 image@sha256 引用}
    depends_on:
      postgres:
        condition: service_healthy
    environment:
      GONDAR_PG_DSN: postgres://\${POSTGRES_USER:-gondar}:\${POSTGRES_PASSWORD}@postgres:5432/\${POSTGRES_DB:-gondar}?sslmode=disable
      ANTHROPIC_API_KEY: \${ANTHROPIC_API_KEY:-}
      OPENAI_API_KEY: \${OPENAI_API_KEY:-}
      GONDAR_LLM_PROVIDER: \${GONDAR_LLM_PROVIDER:-}
      GONDAR_LLM_MODEL: \${GONDAR_LLM_MODEL:-}
      GONDAR_LLM_BASE_URL: \${GONDAR_LLM_BASE_URL:-}
      GONDAR_LLM_PROXY: \${GONDAR_LLM_PROXY:-}
      # 装机代理：宿主环境页的「一键安装」和后台情报同步用。Docker 形态没有
      # config.json，只能走环境变量；服务端读它作为数据库 setting 的兜底。
      GONDAR_INSTALL_PROXY: \${GONDAR_INSTALL_PROXY:-}
      GONDAR_KEY_DIR: /app/keys
    ports:
      - "${PORT}:8787"
      - "127.0.0.1:${PROXY_PORT}:8788"
      # 回连端口映射（按需放开）：容器内 MSF/listener 监听的端口要映射到宿主，
      # agent 才能收到 reverse shell。示例：
      # - "4444-4450:4444-4450"
    volumes:
      - ./data:/app/data
      - keys:/app/keys
      - ./skills:/app/skills
    restart: unless-stopped

volumes:
  pgdata:
  keys:
COMPOSE

  ok "已生成 $INSTALL_DIR/docker-compose.yml"
  info "拉取固定摘要镜像 $IMAGE（摘要固定不等于镜像已验签）..."
  ( cd "$INSTALL_DIR" && docker compose pull )
  ( cd "$INSTALL_DIR" && docker compose up -d )
  ok "容器已启动"
}

# ── --with-tools：宿主渗透工具 ───────────────────
tool_package_installed(){
  case "$1" in
    apt) [ "$(dpkg-query -W -f='${Status}' "$2" 2>/dev/null)" = "install ok installed" ] ;;
    dnf) rpm -q "$2" >/dev/null 2>&1 ;;
    *) return 1 ;;
  esac
}

# A missing optional package must not prevent unrelated dependencies installing.
# Re-read package state after a partial group failure; never reinstall successes.
tool_install_group(){
  local manager="$1"; shift
  local package
  local missing=() command_args=()
  for package in "$@"; do
    if tool_package_installed "$manager" "$package"; then
      info "已安装，跳过：$package"
    else
      missing+=("$package")
    fi
  done
  [ "${#missing[@]}" -gt 0 ] || return 0
  case "$manager" in
    apt) command_args=(apt-get "${APT_PROXY[@]}" install -y) ;;
    dnf) command_args=(dnf "${DNF_PROXY[@]}" install -y) ;;
    *) return 1 ;;
  esac
  if "${command_args[@]}" "${missing[@]}"; then return 0; fi
  warn "分组安装未全部成功，逐项核对并仅补装仍缺失的包"
  for package in "${missing[@]}"; do
    tool_package_installed "$manager" "$package" && continue
    if "${command_args[@]}" "$package"; then
      tool_package_installed "$manager" "$package" && continue
    fi
    TOOL_PACKAGE_FAILURES+=("$package")
    warn "未能确认安装：$package；其他包继续处理"
  done
}

install_tools(){
  if [ "$MODE" = "docker" ]; then
    warn "Docker 形态请在宿主环境页由安装助手按需安装容器内工具。"
    warn "--with-tools 仅用于二进制部署，不在此处批量修改运行中的容器。"
    return 0
  fi
  info "安装常用渗透工具（系统源内）..."
  local APT_PROXY=() DNF_PROXY=() TOOL_PACKAGE_FAILURES=()
  if [ -n "$INSTALL_PROXY" ]; then
    APT_PROXY=(-o "Acquire::http::Proxy=$INSTALL_PROXY" -o "Acquire::https::Proxy=$INSTALL_PROXY")
    DNF_PROXY=(--setopt=proxy="$INSTALL_PROXY")
  fi
  if command -v apt-get >/dev/null 2>&1; then
    export DEBIAN_FRONTEND=noninteractive
    apt-get "${APT_PROXY[@]}" update -qq || warn "apt update 失败，继续尝试"
    tool_install_group apt ca-certificates curl git unzip python3 python3-venv python3-pip
    tool_install_group apt nmap masscan sqlmap hydra whatweb nikto gobuster ffuf john \
      netcat-openbsd dnsutils whois nodejs npm python3-impacket gitleaks
    tool_install_group apt imagemagick libreoffice-writer libreoffice-calc libreoffice-impress poppler-utils
  elif command -v dnf >/dev/null 2>&1; then
    tool_install_group dnf ca-certificates curl git unzip python3 python3-pip
    tool_install_group dnf nmap masscan sqlmap hydra whatweb nikto john nmap-ncat bind-utils nodejs python3-impacket
    tool_install_group dnf ImageMagick libreoffice-writer libreoffice-calc libreoffice-impress poppler-utils
  else
    warn "未识别的包管理器，跳过系统源工具安装"
  fi
  if [ "${#TOOL_PACKAGE_FAILURES[@]}" -gt 0 ]; then
    warn "安装检查完成，仍缺失：${TOOL_PACKAGE_FAILURES[*]}；请在宿主环境页核对可用状态后按需补装。"
  else
    ok "系统源工具安装检查完成"
  fi

  # 非系统源工具（Go 系 / GitHub Release），装不上的在 Web「系统 → 宿主环境」页按需装
  warn "其他工具可在宿主环境页检测版本后安装；已可用且没有确认更新的工具无需重装。"
  warn "SecLists可在宿主环境页按官方提交安装；系统字体与宿主浏览器MCP按需准备，本脚本不会运行滚动的远端安装流程。"
}

# ── 执行部署 ─────────────────────────────────────
if [ "$VERIFY_ONLY" = "1" ]; then
  fetch_release
  ok "发行包下载与签名校验完成；未执行部署或修改系统配置"
  exit 0
fi
case "$MODE" in
  binary) deploy_binary ;;
  docker) deploy_docker ;;
  *) die "未知部署形态: $MODE" ;;
esac

if [ "$WITH_TOOLS" = "1" ]; then install_tools; fi

# 代理要落地到运行期设置，宿主环境页的「一键安装」才用同一个代理。
# 放在最后：此时服务已起、schema 已建。
persist_install_proxy

# ── 健康检查 ─────────────────────────────────────
PORT="${LISTEN_ADDR##*:}"
for _ in $(seq 1 30); do
  if curl -fsS -o /dev/null "http://127.0.0.1:${PORT}/api/health" 2>/dev/null; then
    HOST_IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
    ok "服务已就绪 → http://${HOST_IP:-127.0.0.1}:${PORT}（首次访问设置管理员密码）"
    if [ "$MODE" = "binary" ]; then
      systemctl --no-pager status "$SERVICE" | head -5
    else
      ( cd "$INSTALL_DIR" && docker compose ps )
    fi
    exit 0
  fi
  sleep 2
done
if [ "$MODE" = "binary" ]; then
  warn "60s 内未就绪，查看日志: journalctl -u $SERVICE -n 50"
else
  warn "60s 内未就绪，查看日志: cd $INSTALL_DIR && docker compose logs --tail 50"
fi
exit 1
