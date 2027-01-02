---
name: fetch-recordings
description: 同じ LAN / Wi-Fi にいる lapcam のカメラから、録画 MP4 と osd-feed のログ (CSV) を ssh でダウンロードし、録画 1 回ごとに 1 本へ結合して、ユーザーが指定した場所 (ダウンロードフォルダなど) に保存する。「LAN の lapcam から動画と CSV を取ってきて」「カメラの録画をダウンロードして連結して」と言われた時に使う。SD カードを PC に挿している時は concat-recordings を使う
---

# LAN のカメラから録画と CSV を取って結合する

カメラを探す → ssh でコピーする → `tools/concat-recordings.sh` で結合する、の順。結合の決まり (`ffmpeg -f concat -c copy`
を直接使わない、出力の確かめ方、同じ名前があった時) は `concat-recordings` スキルと同じなので、手順 4 以降はそちらに従う。

引数があれば、カメラの名前や IP・出力先・対象の日付などの指定として扱う: $ARGUMENTS

## 手順

1. **カメラを探す。** IP や名前 (`lapcam-xxxx.local`) の指定が無ければ mDNS で探す (`docs/find-camera.md`):

   ```sh
   (cd tools/find-camera && go run .)     # 名前、IP、機種、版が 1 行ずつ出る
   ```

   1 台ならそれを使う。複数ならどれかを聞く。見つからなければ、同じ LAN にいるか・電源が入っているかをユーザーに聞く。
2. **カメラの中身を見る。** ssh は `root@<IP>` (鍵で入れる前提で `-o BatchMode=yes`。入れなければユーザーに伝える)。
   録画は `/mnt/mmcblk0p1/recordings/%Y/%m/%d/%H-%M-%S.mp4`、ログは同じ名前の `.csv`。日付ごとの本数と容量を見て、
   出力先 (言われていなければ `~/Downloads/<カメラの名前>/`。カメラごとのフォルダにすると、前の出力と名前がぶつからない) とコピー先 (scratchpad の中の新しい空のフォルダ) の空きが足りることを確かめる。
   `ffmpeg` と `ffprobe` があることも見る。
3. **コピーする。** カメラに sftp も rsync も無いので、tar を ssh に流す (`scp -O -r` でもよいが、書き込み中のファイルを
   除けない)。**録画中だと、今書いているクリップは壊れたまま取れてしまう**ので、5 秒あけて 2 回サイズを見て
   変わったファイルと、どれかのプロセスが開いているファイル (`/proc/*/fd`。prudynt の書いている MP4 と、osd-feed が
   録画の間ずっと開いているログ。RaceBox のデータが 5 秒より長く途切れると、録画中のログでもサイズは変わらない) を除く。
   `skip` の下に何も出なければ、除いたものは無い:

   ```sh
   # CAM = root@<IP>、RAW = コピー先 (新しい空のフォルダ)
   ssh -o BatchMode=yes "$CAM" 'cd /mnt/mmcblk0p1 || exit 1
   l() { find recordings -type f \( -name "*.mp4" -o -name "*.csv" \) -exec ls -l {} + | awk "{print \$5, \$NF}" | sort -k2; }
   l >/tmp/fetch.a; sleep 5; l >/tmp/fetch.b
   { echo /; for p in /proc/[0-9]*/fd/*; do readlink "$p"; done 2>/dev/null | grep -E "^/mnt/mmcblk0p1/recordings/.*\.(mp4|csv)\$" | sed "s|^/mnt/mmcblk0p1/||" | sort -u; } >/tmp/fetch.open   # "/": busybox grep -v -f with an empty file prints nothing
   grep -F -x -f /tmp/fetch.a /tmp/fetch.b | sed "s/^[0-9]* //" | grep -v -F -x -f /tmp/fetch.open >/tmp/fetch.list
   echo "skip (still being written):" >&2; { grep -v -F -x -f /tmp/fetch.a /tmp/fetch.b | sed "s/^[0-9]* //"; sed 1d /tmp/fetch.open; } | sort -u >&2
   tar -cf - -T /tmp/fetch.list; rm -f /tmp/fetch.a /tmp/fetch.b /tmp/fetch.open /tmp/fetch.list' | tar -xpf - -C "$RAW"
   ```

   - **ファイルの更新時刻を残す** (tar はそのまま残る。`scp` なら `-p`)。結合のスクリプトが、どのファイルが同じ録画かを
     更新時刻で決める。カメラは起動直後に古い日時 (2026-11-29 15:12 など) で動くので、起動してすぐの録画の冒頭は
     `2026/11/29/` に入り、更新時刻が無いと別々の録画の冒頭どうしがつながる (2027-01-02 に起きた)。
     コピーの後、`ls -lT "$RAW"/recordings/*/*/*` の更新時刻がコピーした時刻になっていないことを見る
   - 特定の日だけなら、その日と、古い日付のフォルダ (その日の録画の冒頭が入っていることがある) を取る: `find recordings` を `find recordings/2027/01/02 recordings/2026/11/29` のようにする
   - コピーした本数が、カメラの一覧 (手順 2) から除いたものを引いた数に合うことを見る
   - 除いたファイルがあった (録画中だった) ことは報告に書く。その録画は途中までしか入らず、録画中のログ (CSV) も
     除かれる。全部ほしい時は、録画を止めてからやり直す。録画を勝手に止めない
4. **結合して確かめる。** `$RAW/recordings` を入力にして、`concat-recordings` スキルの手順 3〜4 をそのまま行う
   (出力先の中の一時フォルダに出して `mv -n`、全部の出力を全編デコード)。
   出力先に同じ名前のファイルが既にあって移せなかった時は、上書きせず、MP4 とその CSV をそろえて別の名前
   (`rec-<日時>_<カメラ名>.mp4` など) で置き、報告に書く。
   加えて、古い日付 (`rec-2026-11-29_...`) の名前の出力は、長さが CSV の最後の `t_ms` とほぼ合うこと、
   CSV の `utc` から本当の録画日時が分かることを見て、報告に本当の日時を書く。
5. **報告する。** カメラの名前と IP、出力ファイルごとのパス・長さ・サイズ・元のファイル数・録画の開始時刻、
   CSV の行数、除いたファイル。ファイル名の時刻はカメラの時計。
   scratchpad のコピーは結合が済んだら消してよい。

## してはいけないこと

- カメラの録画や CSV を消す、録画を止める・始める (頼まれた時だけ。消すなら lapcam の Recordings タブか、
  ユーザーに確かめてから ssh で)
- カメラの上で結合する、カメラの SD カードに出力する

## 関連

- SD カードを PC に挿して取る: `concat-recordings` スキル
- 仕組み: `docs/recording.md` (取り出す、1 本につなぐ)、`docs/osd-feed.md` (録画中のログ)、`docs/find-camera.md`
- ブラウザで取るなら lapcam の Recordings タブ (選んで zip。CSV も入る)
