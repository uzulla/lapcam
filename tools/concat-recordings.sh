#!/bin/sh
# concat-recordings.sh - join prudynt recorder clips (1 file per minute) into
# one MP4 per recording
#
#   tools/concat-recordings.sh <clip dir> <output.mp4 | output dir>
#
# Needs ffmpeg/ffprobe on the Mac (brew install ffmpeg). No re-encoding.
#
# One recording = clips that follow each other without a pause. Where the
# clock in the file names (%H-%M-%S.mp4) jumps further than the previous clip
# was long (Stop recording, then Record again later), a new output starts:
#   <output dir>   rec-2026-11-20_18-25-30.mp4, rec-2026-11-20_22-26-21.mp4, ...
#                  (named after the first clip of each recording)
#   <output.mp4>   output.mp4 when there is one recording, otherwise
#                  output-1.mp4, output-2.mp4, ...
# GAP=<seconds> is how far the jump may exceed the clip length before it counts
# as a pause (default 3: the names are whole seconds and the clips ~60.1 s).
# When the files still have the modification times the camera wrote (SD card,
# tar, cp -p, scp -p; the PC in the camera's time zone), those decide instead:
# a clip continues the clip that was closed when it began. That keeps a
# recording in one piece when the camera's clock was set while it ran (first
# clip under the boot-time date 2026/11/29/, the rest under today's), and
# keeps the first clips of different recordings under that date apart.
# A <clip>.csv next to a clip (osd-feed's log of the RaceBox data, written
# next to the first clip of a recording) is copied to <output>.csv.
# Clips whose names are not %H-%M-%S.mp4 are never split. Files named
# rec-*.mp4 under the clip dir are not read: they are this script's own
# output when the output dir is the clip dir.
#
# Why not a plain `ffmpeg -f concat -c copy`: prudynt's SimpleMP4Muxer does not
# keep the video and audio tracks on the same time base from one file to the
# next (video may start at 179.8s while audio starts at 0s). A plain concat
# then stretches the result to several times its real length. So each clip is
# split into a video-only and an audio-only file, both re-based to start at 0,
# the two tracks are concatenated separately with the audio clip lengths as
# the offsets for both (the video clock runs ~10 s/h slow against the audio
# clock, so audio is the reference), and finally muxed back together.
set -eu

USAGE="usage: $0 <clip dir> <output.mp4 | output dir>"
DIR=${1:?$USAGE}
OUT=${2:?$USAGE}
GAP=${GAP:-3}
case $GAP in
'' | *[!0-9.]* | *.*.*) echo "GAP must be a number of seconds, not '$GAP'" >&2; exit 1 ;;
esac

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/v" "$WORK/a"
: >"$WORK/sessions"

# Clips are numbered in sorted path order: the recorder's file names repeat
# across days (%Y/%m/%d/%H-%M-%S), so the basename alone is not unique. The
# concat lists use paths relative to the list file, so $WORK needs no quoting.
#
# Pass 1: split each clip, and note per clip (line i of $WORK/clips)
#   dur    audio length
#   start  the camera's clock when the clip began: its name and %Y/%m/%d
#          folders, as seconds (day number * 86400 + time of day)
#   end    the camera's clock when the clip was closed: the file's
#          modification time, the same way (local time)
# start and end are empty when unknown.
daysecs() { # daysecs <Y> <m> <d> <secs of day>
	echo "$@" | awk '{
		y = $1; m = $2 + 0; if (m <= 2) { y--; m += 12 }
		print (365 * y + int(y / 4) - int(y / 100) + int(y / 400) + int((153 * (m - 3) + 2) / 5) + $3) * 86400 + $4
	}'
}
: >"$WORK/clips"
: >"$WORK/paths"
i=0
find "$DIR" -name '*.mp4' ! -name 'rec-*.mp4' -print | sort | while IFS= read -r f; do
	i=$((i + 1))
	b=$(printf '%06d.mp4' "$i")
	ffmpeg -nostdin -v error -y -i "$f" -map 0:v -c copy -avoid_negative_ts make_zero "$WORK/v/$b"
	ffmpeg -nostdin -v error -y -i "$f" -map 0:a -c copy -avoid_negative_ts make_zero "$WORK/a/$b"
	# audio span of this clip (last packet's pts + its duration) = offset for
	# the next clip in both tracks. Falls back to one AAC frame (1024 samples)
	# when ffprobe gives no packet duration.
	sr=$(ffprobe -v error -select_streams a:0 -show_entries stream=sample_rate -of csv=p=0 "$WORK/a/$b")
	dur=$(ffprobe -v error -select_streams a:0 -show_entries packet=pts_time,duration_time -of csv=p=0 "$WORK/a/$b" |
		awk -F, -v sr="${sr:-16000}" '{last=$1; d=$2} END{if (d !~ /^[0-9.]+$/) d = 1024 / sr; printf "%.3f", last + d}')

	# (The "/" in front lets a relative path that begins with the year match too.)
	t=$(basename "$f" | awk -F'[-.]' '/^[0-9][0-9]-[0-9][0-9]-[0-9][0-9]\.mp4$/ {print $1 * 3600 + $2 * 60 + $3}')
	ymd=$(printf '/%s\n' "$f" | sed -n 's|.*/\([0-9]\{4\}\)/\([0-9][0-9]\)/\([0-9][0-9]\)/[^/]*$|\1 \2 \3|p')
	start=
	[ -z "$t" ] || [ -z "$ymd" ] || start=$(daysecs $ymd "$t")
	end=
	m=$(date -r "$f" '+%Y %m %d %H %M %S' 2>/dev/null) || m=
	[ -z "$m" ] || end=$(daysecs $(echo "$m" | awk '{print $1, $2, $3, $4 * 3600 + $5 * 60 + $6}'))
	printf '%s|%s|%s\n' "$dur" "$start" "$end" >>"$WORK/clips"
	printf '%s\n' "$f" >>"$WORK/paths"
done

# The order to join the clips in, as lines "<clip number> <new>". <new> is 1
# where a recording starts, 0 where the clip continues the one before it, and
# empty to let the file names decide (pass 2).
#
# When the modification times are those the camera wrote (for at least half
# of the clips, end = start + dur), they decide: a clip continues the clip
# that was closed at the moment it began (its start is within -2 s .. GAP of
# that clip's end). Both are the same clock at the same moment, so this
# holds when the clock is set during a recording. The camera has no
# battery-backed clock: it boots at an old time and jumps to the real one
# (NTP, GPS) a little later, so the first clip of a recording made right
# after boot is named for the old date while the rest are in today's folder,
# and the old date's folder collects the first clips of many recordings,
# which the names alone would join to each other.
# A clip whose name is not %H-%M-%S.mp4 has no start to compare: it is left
# to the names, which never split there.
# Otherwise (a copy that did not keep the times, or a PC in another time
# zone than the camera) the names decide, in path order.
awk -F'|' -v gap="$GAP" '
	{ n = NR; dur[n] = $1; st[n] = $2; en[n] = $3 }
	END {
		ok = 0
		for (i = 1; i <= n; i++) if (st[i] != "" && en[i] != "") {
			d = en[i] - (st[i] + dur[i])
			if (d >= -3 && d <= 3) ok++
		}
		if (n == 0 || ok * 2 < n) { for (i = 1; i <= n; i++) print i, ""; exit }
		for (i = 1; i <= n; i++) {
			if (en[i] == "") continue
			best = 0
			for (j = 1; j <= n; j++) {
				if (j == i || pred[j] || st[j] == "") continue
				d = st[j] - en[i]
				if (d >= -2 && d <= gap && (!best || d < bd)) { best = j; bd = d }
			}
			if (best) { succ[i] = best; pred[best] = i }
		}
		for (pass = 1; pass <= 2; pass++)   # pass 2: what a loop left over
			for (i = 1; i <= n; i++) {
				if (done[i] || (pass == 1 && pred[i])) continue
				# a clip whose name is no time, and the clip after one: the
				# names decide (they are never split), as without the times
				new = (st[i] == "" || loose) ? "" : 1
				for (k = i; k && !done[k]; k = succ[k]) { print k, new; done[k] = 1; new = 0; loose = (st[k] == "") }
			}
	}' "$WORK/clips" >"$WORK/order"

# Pass 2: the recordings. $WORK/sessions gets one output name per recording.
s=0     # recording number
pt=     # previous clip: start (seconds of the day, from its name), day number
pday=   # (from its %Y/%m/%d folders), length, folder
pdur=0
pdir=
while read -r i new; do
	f=$(sed -n "${i}p" "$WORK/paths")
	b=$(printf '%06d.mp4' "$i")
	dur=$(sed -n "${i}p" "$WORK/clips" | cut -d'|' -f1)

	# Same recording as the previous clip, by the names? Not when this one
	# starts later than the previous one ended (+GAP). With the %Y/%m/%d
	# folders the jump is counted over the dates. Without them a start that
	# went backwards is taken as the next midnight, and a new folder without
	# going backwards as a pause of a day or more.
	d=$(dirname "$f")
	t=$(basename "$f" | awk -F'[-.]' '/^[0-9][0-9]-[0-9][0-9]-[0-9][0-9]\.mp4$/ {print $1 * 3600 + $2 * 60 + $3}')
	ymd=$(printf '/%s\n' "$f" | sed -n 's|.*/\([0-9]\{4\}\)/\([0-9][0-9]\)/\([0-9][0-9]\)/[^/]*$|\1 \2 \3|p')
	day=
	[ -z "$ymd" ] || day=$(($(daysecs $ymd 0) / 86400))
	if [ -n "$new" ]; then
		:
	elif [ "$s" -eq 0 ]; then
		new=1
	elif [ -n "$t" ] && [ -n "$pt" ]; then
		[ "$d" = "$pdir" ] && same=1 || same=0
		new=$(awk -v t="$t" -v pt="$pt" -v day="$day" -v pday="$pday" -v pdur="$pdur" -v gap="$GAP" -v same="$same" 'BEGIN {
			jump = t - pt
			if (day != "" && pday != "") jump += (day - pday) * 86400
			else if (jump < 0) jump += 86400
			else if (!same) { print 1; exit }
			print (jump > pdur + gap) ? 1 : 0
		}')
	else
		new=0
	fi
	if [ "$new" -eq 1 ]; then
		s=$((s + 1))
		# name for the output dir form: the date when the clip sits in the
		# %Y/%m/%d folders, plus the clip's own name. -2, -3, ... when an
		# earlier recording of this run already has the name.
		name=$(basename "$f" .mp4)
		[ -z "$ymd" ] || name=$(echo "$ymd" | tr ' ' '-')_$name
		n=1
		u=$name
		while grep -qxF "rec-$u.mp4" "$WORK/sessions"; do
			n=$((n + 1))
			u=$name-$n
		done
		printf '%s\n' "rec-$u.mp4" >>"$WORK/sessions"
	fi
	pt=$t
	pday=$day
	pdur=$dur
	pdir=$d

	# osd-feed's log of the recording (docs/osd-feed.md), next to its first
	# clip under the same name: it goes along with the output
	[ ! -f "${f%.mp4}.csv" ] || printf '%s\n' "${f%.mp4}.csv" >>"$WORK/csv-$s.txt"

	printf "file 'v/%s'\nduration %s\n" "$b" "$dur" >>"$WORK/v-$s.txt"
	printf "file 'a/%s'\nduration %s\n" "$b" "$dur" >>"$WORK/a-$s.txt"
done <"$WORK/order"
total=$(wc -l <"$WORK/sessions")
[ "$total" -gt 0 ] || { echo "no .mp4 files under $DIR" >&2; exit 1; }

s=0
while IFS= read -r name; do
	s=$((s + 1))
	if [ -d "$OUT" ]; then
		out=$OUT/$name
	elif [ "$total" -eq 1 ]; then
		out=$OUT
	else
		out=${OUT%.mp4}-$s.mp4
	fi
	ffmpeg -nostdin -v error -y -f concat -safe 0 -i "$WORK/v-$s.txt" -c copy "$WORK/v-all.mp4"
	ffmpeg -nostdin -v error -y -f concat -safe 0 -i "$WORK/a-$s.txt" -c copy "$WORK/a-all.mp4"
	ffmpeg -nostdin -v error -y -i "$WORK/v-all.mp4" -i "$WORK/a-all.mp4" -map 0:v -map 1:a -c copy "$out"

	echo "$(grep -c '^file ' "$WORK/v-$s.txt") clips -> $out"
	ffprobe -v error -show_entries stream=codec_type,duration -of csv=p=0 "$out"
	# the log(s): <output>.csv; -2, -3, ... when GAP joined several
	# recordings into this output (each log counts t_ms from its own start)
	if [ -f "$WORK/csv-$s.txt" ]; then
		n=0
		while IFS= read -r c; do
			n=$((n + 1))
			log=${out%.mp4}.csv
			[ "$n" -eq 1 ] || log=${out%.mp4}-$n.csv
			cp "$c" "$log"
			echo "log -> $log ($(grep -c '^[0-9]' "$log") rows)"
		done <"$WORK/csv-$s.txt"
	fi
done <"$WORK/sessions"
