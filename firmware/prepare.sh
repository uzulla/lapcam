#!/bin/sh
# prepare.sh - get a Thingino source tree ready to build the lapcam firmware
# image (docs/sdcard.md). Run on the build host, from anywhere:
#   firmware/prepare.sh <thingino-firmware dir> [camera]
#     camera: wyze_cam3_t31x_gc2053_atbm6031 (the default), or another Thingino
#             camera name (configs/cameras/<camera>/ in the tree)
#
# Two things, both safe to re-run (firmware/build.sh runs this first):
#
#  1. Our patches go into the tree - the same ones docs/build.md applies by
#     hand: RTMPS in ffmpeg (patches/thingino-ffmpeg-rtmps.diff on the .mk and
#     the RTMP chunk-size patch), the text/image OSD and the msgChannel warning
#     fix in prudynt, the record-argument fix of the agent adapter - and one
#     more for the image: a camera without a saved Wi-Fi starts as the open
#     access point of wifi-ap (lapcam-xxxx, 100.64.1.1) with lapcam's UI, not as
#     Thingino's setup portal (patches/thingino-wifi-portal-ssid.diff).
#
#  2. user/<camera>/ is written - Thingino's "user layer", baked into the image
#     by its Makefile (see docs/build/local-build-settings.md in the tree):
#       local.fragment  8x8 OSD font (full ASCII) in prudynt
#       prudynt.json    merged into the image's /etc/prudynt.json: stream0 at
#                       720p 10 fps 1 Mbps (what docs/recording.md measured),
#                       OSD pool for the text/image layers, recorder on the SD
#                       card in "recordings", JPEG channel 5 fps
#       thingino.json   merged into /etc/thingino.json: netwatch off (it
#                       reboots the OS when the gateway stops answering ping,
#                       which is worse than the outage for a stream; docs/netwatch.md),
#                       day/night switching off, held at day
#       local.uenv.txt  U-Boot env: red LED on while the bootloader runs, so a
#                       flash from the SD card (1-2 minutes) is visible
#       rootfs/         a second root filesystem overlay (BR2_ROOTFS_OVERLAY in
#                       local.fragment): these files become part of the
#                       read-only rootfs, i.e. what the device/install-*.sh
#                       scripts put on a camera by hand:
#                       init scripts (S37wifi-from-sd S37keys-from-sd S93osd-config
#                       S93youtube-relay S94osd-feed S95beacon S96rec-led
#                       S97lapcam), the helper scripts in /usr/sbin, the button
#                       config (double click = record, 5 s = Wi-Fi AP), the
#                       agent adapter with the record fix, hostname lapcam-xxxx
#                       (Thingino's S04hostname with "lapcam" as the default
#                       name), the _lapcam._tcp mDNS service, timezone
#     Not in overlay/ (the data partition's first content, where they were
#     up to v2.2.0): Thingino formats the data partition when its JFFS2 has a
#     bad block (/init, "Invalid JFFS2 blocks detected"; a power cut while it
#     is written is enough) and on a factory reset, and the camera then came
#     up as plain Thingino: no lapcam, hostname ing-wyze-cam3-xxxx, no Wi-Fi
#     from the card, the setup portal, a button that does not record. In the
#     rootfs they survive that; the camera only loses its settings (password
#     back to root; Wi-Fi and SSH keys come back from the card).
#     rootfs/ and overlay/ are wiped and rootfs/ regenerated. The other files
#     are overwritten; a local.mk or opt/ of your own in user/<camera>/ is left alone.
#
# Taken out of the image: Thingino's web UI with uhttpd, ONVIF, MQTT / Home
# Assistant (prune-rootfs.sh, which this script puts into user/<camera>/ and
# names as BR2_ROOTFS_POST_FAKEROOT_SCRIPT; it tells why and what stays).
#
# Not in the image (the flash is 16 MB: rootfs 5.2 MB, the data partition
# 8.9 MB): the Go programs (lapcam 9 MB, osd-feed 9.5 MB,
# beacon 4 MB) and ffmpeg (2.5 MB) stay on the SD card, where the init scripts
# look for them anyway (firmware/make-sdcard.sh puts them there).
#
# Timezone: LAPCAM_TIMEZONE (default Asia/Tokyo) and LAPCAM_TZ (its POSIX form,
# default JST-9) in the environment; both must change together.

set -e
umask 022 # the overlay's modes end up on the camera

TREE=$1
CAMERA=${2:-wyze_cam3_t31x_gc2053_atbm6031}
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/.." && pwd)
NAME=lapcam
TIMEZONE=${LAPCAM_TIMEZONE:-Asia/Tokyo}
TZ_POSIX=${LAPCAM_TZ:-JST-9}

if [ -z "$TREE" ] || [ ! -f "$TREE/Makefile" ] || [ ! -d "$TREE/package/prudynt-t" ]; then
	echo "Usage: $0 <thingino-firmware dir> [camera]" >&2
	echo "(the directory must be a Thingino source tree; docs/build.md tells how to get one)" >&2
	exit 1
fi
case "$CAMERA" in
"" | *[!A-Za-z0-9_-]*) echo "not a camera name: '$CAMERA'" >&2; exit 1 ;;
esac
if [ ! -d "$TREE/configs/cameras/$CAMERA" ]; then
	echo "no such camera in the tree: configs/cameras/$CAMERA" >&2
	exit 1
fi
EXPECT_HASH=da40db6 # the commit the camera's firmware (BUILD_ID ciao+da40db6) was built from
TREE=$(cd "$TREE" && pwd)

# --- 1. patches --------------------------------------------------------------

# apply_diff <diff> <package>: a git diff against tracked files of the tree.
# Applied once; "already applied" is detected by checking the reverse. A newly
# applied diff changes <package>'s files, which Buildroot would not notice on
# an incremental build: the package is noted in user/<camera>/.rebuild for
# build.sh (make rebuild-<package>).
apply_diff() {
	if git -C "$TREE" apply --check -R "$1" 2>/dev/null; then
		echo "  already applied: $(basename "$1")"
		return
	fi
	if ! git -C "$TREE" apply --check "$1" 2>/dev/null; then
		# an earlier version of this patch may be in the tree: the files it
		# touches are ours to restore (they are tracked, so nothing is lost)
		for f in $(sed -n 's|^+++ b/||p' "$1"); do
			if ! git -C "$TREE" diff --quiet -- "$f" 2>/dev/null; then
				echo "  restoring $f (an older version of $(basename "$1") was in it)"
				git -C "$TREE" checkout -q -- "$f"
			fi
		done
	fi
	if git -C "$TREE" apply --check "$1" 2>/dev/null; then
		git -C "$TREE" apply "$1"
		echo "  applied: $(basename "$1") (rebuilds $2)"
		mkdir -p "$TREE/user/$CAMERA"
		echo "$2" >>"$TREE/user/$CAMERA/.rebuild"
	else
		echo "patch does not apply (tree changed?): $1" >&2
		git -C "$TREE" apply --check "$1" || true
		exit 1
	fi
}

# put_patch <diff> <package dir/name.patch> <package>: Buildroot applies every
# *.patch in a package's directory to that package's source, in name order,
# when it extracts the package: a new or changed patch needs the package
# rebuilt from scratch (noted for build.sh like apply_diff does).
put_patch() {
	if [ -f "$TREE/$2" ] && cmp -s "$1" "$TREE/$2"; then
		echo "  in place: $2"
	else
		cp "$1" "$TREE/$2"
		echo "  copied: $2 (rebuilds $3)"
		mkdir -p "$TREE/user/$CAMERA"
		echo "$3" >>"$TREE/user/$CAMERA/.rebuild"
	fi
}

echo "Patches in $TREE"
apply_diff "$REPO/patches/thingino-ffmpeg-rtmps.diff" thingino-ffmpeg
put_patch "$REPO/patches/thingino-ffmpeg-rtmp-chunk-size.diff" package/thingino-ffmpeg/0002-rtmp-chunk-size.patch thingino-ffmpeg
put_patch "$REPO/patches/prudynt-osd-textfile.diff" package/prudynt-t/0001-osd-textfile.patch prudynt-t
put_patch "$REPO/patches/prudynt-msgchannel-warning.diff" package/prudynt-t/0002-msgchannel-warning.patch prudynt-t
put_patch "$REPO/patches/prudynt-stream-clients.diff" package/prudynt-t/0003-stream-clients.patch prudynt-t
put_patch "$REPO/patches/prudynt-rtsp-timeout-monotonic.diff" package/prudynt-t/0004-rtsp-timeout-monotonic.patch prudynt-t
apply_diff "$REPO/patches/thingino-agent-adapter-record-args.diff" prudynt-t
# a camera without a saved Wi-Fi starts as the access point of wifi-ap (open,
# named like the camera, 100.64.1.1) instead of Thingino's setup portal: the
# button and lapcam's Wi-Fi tab work there the same as after a 5-second hold,
# and the last network can be removed in the tab (lapcam looks for the
# patch's mark "lapcam-no-wifi-ap" in the script). The portal's own network
# name (not reached any more) is the hostname too, not THINGINO-<4 hex>
apply_diff "$REPO/patches/thingino-wifi-portal-ssid.diff" wifi

# The image's BUILD_ID is "<branch>+<hash>" (e.g. ciao+da40db6); device/common.sh
# accepts only the value the camera shipped with. A detached checkout would give
# "HEAD+da40db6", so the branch has to be named ciao.
branch=$(git -C "$TREE" rev-parse --abbrev-ref HEAD 2>/dev/null || echo "")
hash=$(git -C "$TREE" rev-parse --short=7 HEAD 2>/dev/null || echo unknown)
if [ "$hash" != "$EXPECT_HASH" ]; then
	echo "WARNING: the tree is at $hash, not $EXPECT_HASH: BUILD_ID will differ from the camera's, device/common.sh will refuse the image, and the patches may not fit" >&2
fi
if [ "$branch" != "ciao" ]; then
	# only a 'ciao' that does not exist yet, or already points here, is
	# touched: never move somebody's branch
	if git -C "$TREE" rev-parse -q --verify refs/heads/ciao >/dev/null 2>&1 &&
		[ "$(git -C "$TREE" rev-parse refs/heads/ciao)" != "$(git -C "$TREE" rev-parse HEAD)" ]; then
		echo "the tree is on '$branch' and a branch 'ciao' exists at another commit; the build needs HEAD on a branch named ciao (BUILD_ID is branch+hash). Move or delete that branch first" >&2
		exit 1
	fi
	echo "  the tree is on '$branch' (BUILD_ID would be $branch+$hash): putting a branch 'ciao' on this commit"
	git -C "$TREE" checkout -q -B ciao
	branch=ciao
fi
echo "  BUILD_ID will be $branch+$hash"

# --- 2. user/<camera>/ -------------------------------------------------------

U=$TREE/user/$CAMERA
O=$U/rootfs
echo "User layer $U"
# overlay/: where these files were before (the data partition); a tree
# prepared by an older prepare.sh must not put them there as well
rm -rf "$O" "$U/overlay"
mkdir -p "$O/etc/init.d" "$O/etc/mdns.d" "$O/usr/sbin"

# install <src> <dst-in-rootfs> <mode>
put() {
	cp "$1" "$O$2"
	chmod "$3" "$O$2"
}

# BR2_ROOTFS_OVERLAY: Thingino's own overlay (configs/fragments/core.fragment)
# and then ours, which may replace its files (S04hostname)
if ! grep -q '^BR2_ROOTFS_OVERLAY="$(BR2_EXTERNAL_THINGINO_PATH)/overlay"$' "$TREE/configs/fragments/core.fragment"; then
	echo "Thingino's BR2_ROOTFS_OVERLAY is no longer the single directory this script appends to: $TREE/configs/fragments/core.fragment" >&2
	exit 1
fi
# local.fragment's line replaces the setting: an overlay another fragment adds
# (none does at da40db6) would silently drop out of the image
others=$(grep -rl '^BR2_ROOTFS_OVERLAY=' "$TREE/configs" | grep -v '/configs/fragments/core\.fragment$' || true)
if [ -n "$others" ]; then
	echo "other fragments set BR2_ROOTFS_OVERLAY too; local.fragment's line would drop their overlays:" >&2
	echo "$others" >&2
	exit 1
fi
cat >"$U/local.fragment" <<EOF
# lapcam (firmware/prepare.sh): full-ASCII 8x8 font for the text OSD
BR2_PACKAGE_PRUDYNT_T_OSD_FONT_8X8=y
# lapcam's files go into the rootfs (see prepare.sh for why not the data partition)
BR2_ROOTFS_OVERLAY="\$(BR2_EXTERNAL_THINGINO_PATH)/overlay \$(BR2_EXTERNAL_THINGINO_PATH)/user/$CAMERA/rootfs"
# Thingino's web UI, ONVIF, MQTT / Home Assistant are taken out of the image (firmware/prune-rootfs.sh)
BR2_ROOTFS_POST_FAKEROOT_SCRIPT="\$(BR2_EXTERNAL_THINGINO_PATH)/user/$CAMERA/prune-rootfs.sh"
EOF
cp "$HERE/prune-rootfs.sh" "$U/prune-rootfs.sh"
chmod 755 "$U/prune-rootfs.sh"

# prudynt.json is merged into /etc/prudynt.json when the prudynt-t package is
# installed, so a change here needs that package rebuilt (thingino.json is
# merged at the end of every build, and rootfs/ is copied into the rootfs by every build)
cat >"$U/prudynt.json.new" <<'EOF'
{
  "general": {
    "osd_pool_size": 2048
  },
  "recorder": {
    "device_path": "recordings",
    "mount": "/mnt/mmcblk0p1"
  },
  "stream0": {
    "bitrate": 1024,
    "fps": 10,
    "gop": 20,
    "height": 720,
    "max_gop": 30,
    "width": 1280
  },
  "stream2": {
    "fps": 5,
    "jpeg_quality": 60
  }
}
EOF
if [ -f "$U/prudynt.json" ] && cmp -s "$U/prudynt.json" "$U/prudynt.json.new"; then
	rm -f "$U/prudynt.json.new"
else
	if [ -f "$U/prudynt.json" ]; then
		echo "  prudynt.json changed (rebuilds prudynt-t)"
		echo prudynt-t >>"$U/.rebuild"
	fi
	mv -f "$U/prudynt.json.new" "$U/prudynt.json"
fi

# daynight: Thingino's day/night switching (IR cut filter, IR LEDs, black and
# white at night) is for surveillance; in a car the IR only lights up the
# windscreen and the switch changes the picture mid-stream in tunnels and
# shade. Disabled and held at day; daynightd itself keeps running idle (its
# init script also creates the API key prudynt and the agent need)
cat >"$U/thingino.json" <<'EOF'
{
  "daynight": {
    "enabled": false,
    "force_mode": "day"
  },
  "netwatch": {
    "enabled": false
  }
}
EOF

for s in S37wifi-from-sd S37keys-from-sd S93osd-config S93youtube-relay S94osd-feed S95beacon S96rec-led S97lapcam; do
	put "$REPO/device/$s" /etc/init.d/$s 755
done
for s in osd-config youtube-relay rec-led rec-button wifi-ap; do
	put "$REPO/device/$s" /usr/sbin/$s 755
done

# the agent's backend adapter (the Rec button of Thingino's UI and lapcam's
# recording go through it): the build installs prudynt's adapter and then
# thingino-agent's "null" one on top of it, so the image has the null adapter
# like the shipped firmware (docs/recording.md). The rootfs overlay puts the
# prudynt one with the record-argument fix in place, as install-agent-adapter.sh does
mkdir -p "$O/usr/libexec/agent"
put "$REPO/device/agent-adapter" /usr/libexec/agent/adapter.sh 644

# button config: Thingino's file with the two edits install-rec-button.sh and
# install-wifi-ap.sh make on a camera (comments mark them)
src=$TREE/package/thingino-button/files/thingino-button.conf
dst=$O/etc/thingino-button.conf
awk '
/^KEY_ENTER TIMED 0\.1 tell %ip$/ { print "#" $0 "   # moved to rec-button (single click)"; next }
/^KEY_ENTER TIMED 5 \/sbin\/wlan reset;reboot$/ { print "#" $0 "   # replaced by wifi-ap"; print "KEY_ENTER TIMED 5 /usr/sbin/wifi-ap"; next }
{ print }' "$src" >"$dst"
printf '\n# rec-button: double click starts/stops SD recording, single click tells the IP\nKEY_ENTER PRESS 0 /usr/sbin/rec-button press\nKEY_ENTER RELEASE 0 /usr/sbin/rec-button release\n' >>"$dst"
if ! grep -q '^#KEY_ENTER TIMED 0\.1 tell %ip' "$dst" || ! grep -q '^KEY_ENTER TIMED 5 /usr/sbin/wifi-ap$' "$dst" || grep -q '^KEY_ENTER TIMED 5 /sbin/wlan' "$dst"; then
	echo "Thingino's thingino-button.conf no longer has the lines this script edits: $src" >&2
	exit 1
fi
chmod 644 "$dst"

# hostname: lapcam-<4 hex>, the 4 hex being the end of the base MAC address
# the camera derives from its SoC (two cameras on one network then have
# different names; the Wi-Fi MAC itself is that address plus one, so the 4
# hex are not the Wi-Fi MAC's). The setup portal's and wifi-ap's networks
# take the hostname as their name, so the phone sees the same lapcam-xxxx.
# Thingino's S04hostname does exactly this ("<default>-<suffix>" when the
# name is the default or an earlier auto-generated one, a custom name kept),
# with the default taken from /etc/os-release, which the build sets to
# ing-wyze-cam3. The image carries Thingino's script with that one function
# answering "lapcam" instead; a name set by hand (device/set-camera-name.sh)
# is kept as before. The rootfs's /etc/hostname is ing-wyze-cam3 (the build
# writes it after the overlays), which the script would take for a custom
# name and keep: a second edit (hostname-default.awk) makes it treat
# Thingino's default, and a name generated from it (ing-wyze-cam3-xxxx), like
# its own. /etc/hosts is left to it.
src=$TREE/overlay/etc/init.d/S04hostname
dst=$O/etc/init.d/S04hostname
if ! grep -q 'sed -n .s/^HOSTNAME=//p. \$OS_RELEASE_FILE' "$src"; then
	echo "Thingino's S04hostname no longer reads the default name the way this script expects: $src" >&2
	exit 1
fi
{
	echo "#!/bin/sh"
	echo "# lapcam (firmware/prepare.sh): Thingino's S04hostname with the default name"
	echo "# \"$NAME\" instead of the one in /etc/os-release, so cameras are named $NAME-<4 hex>"
	sed -e '1{/^#!/d;}' -e "s|echo \"\$(sed -n 's/^HOSTNAME=//p' \$OS_RELEASE_FILE)\"|echo $NAME|" "$src" |
		awk -f "$HERE/hostname-default.awk"
} >"$dst"
chmod 755 "$dst"
if ! grep -q "echo $NAME\$" "$dst" || ! grep -q '^	os_hostname=' "$dst" || ! grep -q "is Thingino's default and should be generated" "$dst"; then
	echo "could not put the default name into $dst" >&2
	exit 1
fi
sh -n "$dst" || { echo "the edited S04hostname does not parse: $dst" >&2; exit 1; }

# the release this image belongs to (docs/release.md): lapcam reads it and
# compares it with its own version; tools/find-camera sees it in mDNS
VERSION=$(sh "$REPO/tools/version.sh")
cat >"$O/etc/lapcam-release" <<EOF
VERSION=$VERSION
COMMIT=$(git -C "$REPO" rev-parse --short=7 HEAD 2>/dev/null || echo unknown)
BUILD_DATE=$(date -u +%Y-%m-%dT%H:%MZ)
THINGINO=$branch+$hash
CAMERA=$CAMERA
EOF
chmod 644 "$O/etc/lapcam-release"

# mDNS: _lapcam._tcp next to Thingino's own services (tools/find-camera looks for it)
cat >"$O/etc/mdns.d/$NAME.service" <<EOF
# lapcam (firmware/prepare.sh)
type _${NAME}._tcp
port 80
txt product=$CAMERA
txt version=$VERSION
txt thingino=$branch+$hash
EOF

# U-Boot: red LED on while the bootloader runs. Thingino's U-Boot applies the
# env's gpio_* lists at start (gpio_default sets 38O = red off; gpio_user comes
# right after it and is free for us): 38o drives the pin low, which is on for
# this active-low LED. The kernel's LED driver turns it off again when it
# probes, so solid red means "in U-Boot": 2 seconds on a normal boot, the
# whole 1-2 minutes while autoupdate-full.bin is written from the SD card.
# Thingino's blue blink (S00blink) follows while the init scripts run.
cat >"$U/local.uenv.txt" <<'EOF2'
# lapcam (firmware/prepare.sh): red LED on while U-Boot runs (see the script)
gpio_user=38o
EOF2

# timezone, the way Thingino's own UI stores a user's choice
echo "$TIMEZONE" >"$O/etc/timezone"
echo "$TZ_POSIX" >"$O/etc/TZ"
echo user >"$O/etc/timezone.source"

echo "  $(find "$O" -type f | wc -l | tr -d ' ') rootfs files, local.fragment, local.uenv.txt, prudynt.json, thingino.json; lapcam version $VERSION"
echo "Done. Build with: firmware/build.sh $TREE $CAMERA"
