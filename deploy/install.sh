#!/bin/sh
# appquota install / upgrade from an unpacked release archive. Run on the router in the Entware shell:
#   sh ./install.sh
# Keeps an existing config and state. A new install starts in observation mode (dry-run) with an empty config,
# which the service creates itself. An upgrade from 0.1.x carries the MODE= of the old init script over to the
# config ("mode"), so a working "run" does not fall back to "dry-run".
# PREFIX is for tests only: the init entry and uninstall.sh always use /opt.
set -eu
PREFIX=${PREFIX:-/opt}
SRC=$(cd "$(dirname "$0")" && pwd)
BIN=$PREFIX/sbin/appquota
INIT=$PREFIX/etc/init.d/S99appquota
CONF=$PREFIX/etc/appquota/config.json
SHARE=$PREFIX/share/appquota

for f in appquota uninstall.sh config.example.json; do
	[ -f "$SRC/$f" ] || { echo "install: нет файла $SRC/$f" >&2; exit 1; }
done
chmod 755 "$SRC/appquota"
if ! "$SRC/appquota" version >/dev/null 2>&1; then
	echo "install: бинарник не запускается на этом роутере ($(uname -m)) — скачайте архив для своей архитектуры:" >&2
	echo "         MIPS little-endian (Entware mipselsf) → appquota-mipsel.tar.gz, aarch64 → appquota-aarch64.tar.gz;" >&2
	echo "         MIPS big-endian (Entware mipssf) не поддерживается" >&2
	exit 1
fi

# set -e does not stop on a failed command inside an && list: every copy step checks itself.
# On failure the previous version (still in place, or already replaced as a whole) is started again.
fail() {
	echo "install: $* — установка прервана" >&2
	rm -f "$BIN.new"
	[ -x "$INIT" ] && [ -x "$BIN" ] && "$INIT" start
	exit 1
}

# The init entry of 0.1.x was a shell script with the mode in it; now it is a link to the binary.
mode=""
if [ -f "$INIT" ] && [ ! -L "$INIT" ]; then
	old=$(sed -n 's/^MODE=\([a-z-]*\).*/\1/p' "$INIT" | head -n 1)
	case "$old" in run|dry-run) mode=$old ;; esac
fi
[ -e "$INIT" ] && { "$INIT" stop || true; }

mkdir -p "$PREFIX/sbin" "$PREFIX/etc/init.d" "$SHARE" || fail "не удалось создать каталоги в $PREFIX"
# copy to a temp name first: overwriting a running binary fails with "Text file busy";
# a full flash leaves only the temp file, which fail() removes
cp "$SRC/appquota" "$BIN.new" || fail "не удалось скопировать бинарник (место в $PREFIX: df -h $PREFIX)"
chmod 755 "$BIN.new" || fail "chmod $BIN.new"
mv "$BIN.new" "$BIN" || fail "не удалось заменить $BIN"
if [ -n "$mode" ]; then
	"$BIN" mode "$mode" -if-unset -config "$CONF" >/dev/null || fail "не удалось перенести режим $mode в $CONF"
fi
# "Отключить" on the page is undone by a reinstallation (the page says so); a broken state is not an obstacle:
# the service sets it aside on start
"$BIN" reenable -state-dir "$PREFIX/var/appquota" || echo "install: отметка «сервис отключён» не снята" >&2
ln -sf ../../sbin/appquota "$INIT" || fail "не удалось создать $INIT"
cp "$SRC/uninstall.sh" "$SHARE/uninstall.sh" || fail "не удалось скопировать uninstall.sh"
chmod 755 "$SHARE/uninstall.sh" || fail "chmod uninstall.sh"
cp "$SRC/config.example.json" "$SHARE/config.example.json" || fail "не удалось скопировать config.example.json"

# Earlier versions suggested a second KeenDNS proxy "appquota-lan" without a password for the home network.
# The page now always asks for a sign-in; the proxy is removed so that no passwordless entry is left.
if command -v ndmc >/dev/null 2>&1 && ndmc -c "show running-config" 2>/dev/null | grep -Eq "^[[:space:]]*ip http proxy appquota-lan[[:space:]]*\$"; then
	ndmc -c "no ip http proxy appquota-lan" >/dev/null 2>&1 && ndmc -c "system configuration save" >/dev/null 2>&1 &&
		echo "Удалён прокси appquota-lan (вход без пароля из домашней сети больше не поддерживается)"
fi

[ -f "$CONF" ] || echo "Новая установка: режим наблюдения, группы и правила настраиваются в веб-интерфейсе (пример: $SHARE/config.example.json)"
echo "appquota $("$BIN" version), режим $("$BIN" mode -config "$CONF")"
"$INIT" start
