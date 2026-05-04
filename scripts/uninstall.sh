#!/bin/sh
# uninstall.sh - remove pfsense-meshview from a FreeBSD/pfSense host.
set -eu

PREFIX="${PREFIX:-/usr/local}"

if [ "$(id -u)" -ne 0 ]; then
    echo "must run as root" >&2
    exit 1
fi

echo "==> Stopping service"
service meshview stop 2>/dev/null || true
sysrc -x meshview_enable 2>/dev/null || true

echo "==> Removing files"
rm -f  "$PREFIX/sbin/meshview"
rm -f  "$PREFIX/etc/rc.d/meshview"
rm -f  "$PREFIX/www/widgets/widgets/meshview.widget.php"
rm -f  "$PREFIX/www/widgets/widgets/meshview_proxy.php"
rm -f  "$PREFIX/www/widgets/include/meshview.inc"

echo "==> Config preserved at $PREFIX/etc/meshview/ (delete manually if desired)"
echo "Done."
