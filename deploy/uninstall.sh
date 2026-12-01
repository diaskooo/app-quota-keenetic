#!/bin/sh
# appquota uninstall: stop the daemon first (it would re-apply profiles), restore the hosts' original
# NTCE filter profiles, remove the web proxy entry and appquota files. Safe to run twice.
set -u
BIN=/opt/sbin/appquota
INIT=/opt/etc/init.d/S99appquota

[ -x "$INIT" ] && "$INIT" stop

if [ -x "$BIN" ]; then
	if ! "$BIN" uninstall -config /opt/etc/appquota/config.json -state-dir /opt/var/appquota; then
		echo "uninstall: restoring profiles failed — files are kept, fix the error and run again" >&2
		exit 1
	fi
fi

ndmc -c "no ip http proxy appquota" >/dev/null 2>&1
ndmc -c "no ip http proxy appquota-lan" >/dev/null 2>&1
ndmc -c "system configuration save" >/dev/null 2>&1

rm -f "$INIT" "$BIN"
rm -rf /opt/etc/appquota /opt/var/appquota /opt/share/appquota /opt/var/run/appquota.pid /tmp/appquota.log /tmp/appquota.log.1
echo "appquota removed"
