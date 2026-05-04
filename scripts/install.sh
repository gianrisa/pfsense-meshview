#!/bin/sh
# install.sh - install pfsense-meshview on a FreeBSD/pfSense host.
#
# Run as root on the pfSense box after extracting the release tarball.
# Idempotent: re-running upgrades binary + widget files in place.

set -eu

PREFIX="${PREFIX:-/usr/local}"
ETCDIR="$PREFIX/etc/meshview"
SBIN="$PREFIX/sbin"
WIDGETS="$PREFIX/www/widgets/widgets"
INCLUDES="$PREFIX/www/widgets/include"
RCDIR="$PREFIX/etc/rc.d"

HERE="$(cd "$(dirname "$0")/.." && pwd)"

if [ "$(id -u)" -ne 0 ]; then
    echo "must run as root" >&2
    exit 1
fi

echo "==> Installing meshview binary"
install -d "$SBIN"
install -m 0755 "$HERE/bin/meshview" "$SBIN/meshview"

echo "==> Installing config"
install -d "$ETCDIR"
if [ ! -f "$ETCDIR/meshview.conf" ]; then
    install -m 0644 "$HERE/scripts/meshview.conf.default" "$ETCDIR/meshview.conf"
    echo "    new config:    $ETCDIR/meshview.conf"
else
    echo "    keeping existing config"
fi

echo "==> Installing rc.d script"
install -m 0755 "$HERE/rc/meshview" "$RCDIR/meshview"

echo "==> Installing dashboard widget"
install -d "$WIDGETS" "$INCLUDES"
install -m 0644 "$HERE/widget/widgets/meshview.widget.php" "$WIDGETS/"
install -m 0644 "$HERE/widget/widgets/meshview_proxy.php"  "$WIDGETS/"
install -m 0644 "$HERE/widget/include/meshview.inc"        "$INCLUDES/"

echo "==> Enabling service"
sysrc meshview_enable=YES >/dev/null

echo
echo "Done. Next steps:"
echo "  1. Edit $ETCDIR/meshview.conf if you want a specific capture iface"
echo "  2. service meshview start"
echo "  3. tail -f /var/log/meshview.log"
echo "  4. Add the 'LAN Mesh & Devices' widget from the pfSense dashboard"
