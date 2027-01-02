# osd-feed: OSD テキストを自動更新する常駐プログラム

[OSD オーバーレイ](osd.md) の矩形に出す文字列と画像 (ロゴ、RaceBox の G ボールと走行図) を、カメラ上の常駐プログラム
`osd-feed` が **データ源 (source) → テンプレート → ファイル** の流れで書き続ける。lapcam の SD カードには `osd-feed` と
設定 `osd-feed.json` (`firmware/sdcard/osd-feed.json`: ラップタイム、ロゴ、G ボール、走行図、速度。MEM / CPU のテキストは無効の `textfile2` に入っている) と `logo.png` が
最初から入っていて、ファームウェアの `S94osd-feed` が起動する ([sdcard.md](sdcard.md))。テキストのテンプレートとロゴは
lapcam の OSD タブで変える ([lapcam.md](lapcam.md))。この文書は設定ファイルの形式、source とテンプレートの仕様、計測。

```
osd-feed (Go、SD カードから実行)
  sources ─ それぞれ自分の間隔で取得して最新値を持つ ─┐
    meminfo  /proc/meminfo                               │
    cpu      /proc/stat, /proc/loadavg                   │  250ms ごとに描く
    tick     0→100 をループするカウンタ                  ├─▶ スロットごとの text/template
    clock    時刻                                        │      → cols×rows に切る → ASCII 以外を ? に
    http     URL を GET して JSON をそのまま値に          │      → 前回と違う時だけ tmp + mv で書く
    udp      送られてくる JSON (RaceBox など) の最新値    │
    laptimer udp の位置が計測線を横切った時刻 → ラップ    ┘
  imagefile ─ SD の透過 PNG → 生 BGRA (width×height) ──────▶ 画像スロットのファイル (PNG が変わった時だけ)
              + G ボール (udp の G から。玉が動いた時だけ) ─┘
```

- **言語は Go**。カメラにはインタプリタが無く、Mac で `go build` したバイナリ (静的、libc 非依存) がそのまま動く。
  外部データに必要な HTTP / JSON / タイムアウト / 並行取得が標準ライブラリで済むのが選んだ理由
- **バイナリ (約 8MB) と設定は SD カードに置く** (`/mnt/mmcblk0p1/osd-feed`、`osd-feed.json`)。内蔵フラッシュ
  (フラッシュは 16 MB、データ領域は 8.9 MB) には入らない。ファームウェアに入っているのは起動スクリプト `S94osd-feed` だけで、
  SD に両方あれば起動、無ければ何もしない
- 実測 (720p 配信中の Wyze Cam v3): 4 Hz 更新で CPU 0.8%、RSS 8MB で頭打ち (下の「計測」)
- prudynt との約束は [osd.md](osd.md) のとおり: tmpfs 上に一時ファイルを書いて `mv`。**フラッシュには何も書かない**
- 矩形の**有効化・位置・大きさは osd-feed の仕事ではない**。lapcam の OSD タブ (= SD の `prudynt-osd.json`) で行う
  (有効になっていないスロットに書いても映らない。起動時のログに出る)。同じファイルを他のプログラムが書くと次の描画で
  上書きされる (消されてもファイルが無いのに気づいて書き直す)
- **SD カードは動作中に抜かない前提** (バイナリを SD から直接実行している。抜くとプロセスが異常終了し、終了時の
  ファイル削除も走らないので、最後の表示が残る)

## 起動・停止・確認

- 起動・停止: `service start osd-feed` / `service stop osd-feed` / `service disable osd-feed`。ログは `logread | grep osd-feed`
- 設定を変えたら `service restart osd-feed` (lapcam の OSD タブでテンプレートを保存した時は lapcam がやる)。先に
  `/mnt/mmcblk0p1/osd-feed -once` を実行すると、各スロットの描画結果を標準出力に 1 回出して終わるので、テンプレートの
  確認に使える。`udp` の source は最初の 1 件が届くまで `timeout_ms` (既定 3 秒) 待つ。付属の設定のように `udp` の source があると、
  動いている osd-feed がそのポート (`:5005`) を使っているので、`service stop osd-feed` してから `-once` を実行し、終わったら `service start osd-feed`
  (止めている間は OSD が消える)
- 終了時に書いていたファイル (`/run/prudynt/osd-text*`) は消す (`clear_on_exit`)
- バイナリの更新は SD カードを作り直す ([sdcard.md](sdcard.md)) か、`device/osd-feed/build.sh` (Mac/PC で。Go 1.25 以降。
  `dist/osd-feed` ができる) の出力を SD の `osd-feed` に置き換える (実行属性は FAT なので不要)。動いている最中は同じファイルに上書きできない (`Text file busy`) ので、
  `service stop osd-feed` → 置き換え → `service start osd-feed` の順 (`device/install-osd-feed.sh` もそうしている)

### 素の Thingino に手で入れる場合

自前のファームウェアを焼かずに、素の Thingino に入れる時だけ:

```sh
device/osd-feed/build.sh
device/install-osd-feed.sh root@<camera-ip>       # SD にバイナリと (無ければ) 設定例、overlay に S94osd-feed を置いて起動
```

手で置くなら: `dist/osd-feed` → SD の `osd-feed`、`device/osd-feed/osd-feed.json.example` → SD の `osd-feed.json`、
`device/S94osd-feed` → `/etc/init.d/S94osd-feed` (chmod +x)。消す:
`service stop osd-feed; rm /etc/init.d/S94osd-feed /mnt/mmcblk0p1/osd-feed /mnt/mmcblk0p1/osd-feed.json`。

## 設定 (`osd-feed.json`)

```json
{
  "interval_ms": 250,
  "sources": {
    "mem":   { "type": "meminfo", "interval_ms": 1000 },
    "tick":  { "type": "tick",    "interval_ms": 100 },
    "clock": { "type": "clock",   "interval_ms": 1000 }
  },
  "slots": {
    "textfile": {
      "template": "MEM {{lpad 3 .mem.free_mb}}MB free  {{lpad 3 .mem.used_pct}}% used\n{{bar 30 .tick.pct}} {{lpad 3 .tick.pct}}%\n{{.clock.date}} {{.clock.hms}}"
    },
    "textfile2": { "template": "{{.clock.hms}}" }
  }
}
```

| キー | 意味 |
|---|---|
| `interval_ms` | 描く間隔 (既定 250、下限 100)。prudynt 側がファイルを見るのは 100ms ごとなので、それより短くしても速くならない |
| `clear_on_exit` | 終了時にスロットのファイルを消す (既定 true) |
| `log` | 録画中、RaceBox のデータを CSV で録画の隣に書き出す ([下記](#録画中のログ-csv))。`source` (RaceBox の `udp` source の名前。必須)、`car` (車の値の `udp` source の名前。書けば `car_*` の列が付く)、`car_keys` (車のどの値を、どの順で列にするか)、`dir` (録画フォルダ。普通は書かない) |
| `clock` | ネットワーク (NTP) が無い所で、カメラの時計を RaceBox の GPS の時刻で合わせる ([下記](#カメラの時計を-gps-で合わせる))。`source` (RaceBox の `udp` source の名前。必須)、`min_diff_s` (時計がこの秒数以上ずれている時だけ合わせる。既定 2、1 から 86400)。付属の設定では有効 |
| `sources.<名前>` | データ源。`type` と `interval_ms` (取得間隔、既定 1000)、type ごとの項目 (下表)。名前はテンプレートから `.<名前>.<キー>` で参照する |
| `slots.imagefile` 〜 `slots.imagefile4` | 画像スロット ([osd.md](osd.md#画像-ロゴなど-を重ねる-osdimagefile))。4 枚は別々に置ける (ロゴ、G ボール、走行図、リモートカメラ)。`png` (SD カード上の透過 PNG) か `url` (JPEG / PNG を取ってくる URL。[下記](#リモートカメラ-url-から取る画像)。`interval_ms` で取得間隔)、`fit` (`contain` = 縮めて収める・拡大はしない・中央配置、`none` = そのまま中央に置き、はみ出た分は切る。既定 `contain`)、`png_box` (PNG を置く場所 `{"x","y","width","height"}`。既定はスロット全体)、`gball` ([G ボール](#racebox-の-g-ボールと速度))、`track` ([走行図](#racebox-の-gps-から走行図))。`png`、`url`、`gball`、`track` の少なくとも 1 つが要る (`png` と `url` は同時には書けない)。`width` / `height` / `path` は普通は書かない (prudynt から読む) |
| `slots.<スロット>` | `textfile` / `textfile2` / `textfile3`。`template` は Go の text/template (lapcam の OSD タブのテキスト枠で編集するのがこれ)。`path` / `cols` / `rows` は普通は書かない: 起動時と以後 30 秒ごとに prudynt から読んで追従する (OSD タブで大きさを変えれば 30 秒以内に切る幅も変わる。prudynt が答えない時は docs/osd.md の既定値)。**ここに書いた値は prudynt の値より常に優先される**ので、OSD タブで変えたのに反映されない時はここに古い値が残っていないか見る |

### source の種類

| `type` | 出す値 | 追加の設定 |
|---|---|---|
| `meminfo` | `free_kb` `free_mb` `total_mb` `used_pct` (buffers/cache は空きに数える。`free` コマンドと同じ) | — |
| `cpu` | `used_pct` (前回の取得からの CPU 使用率。`/proc/stat` の `cpu` 行、iowait は空きに数える。起動直後の 1 回目は起動からの平均) `load1` `load5` `load15` (`/proc/loadavg` の文字列そのまま、例 `0.52`) | — |
| `tick` | `n` (0→max をループ) `pct` (n の百分率) `max` | `step` (1 回の増分、既定 1)、`max` (既定 100)。`interval_ms` 100 で 10 秒で 1 周 |
| `clock` | `hms` `date` `unix` (カメラのローカル時刻。`/etc/TZ` の POSIX 形式を読む。DST の規則は無視) | — |
| `udp` | 受け取った JSON オブジェクトのメンバーがキー (入れ子は `http` と同じく `_` でつなぐ。`{"g":{"x":0.1}}` → `.rb.g_x`)。**数値は文字のまま持つ** (`json.Number`。表示する分だけ使う時に変換する)。配列は値を使わない (形が壊れていれば、その 1 件は捨てる)。最後に届いた 1 件を取得のたびに読むので、1 秒に 25 件届いても解析は `interval_ms` ごとの 1 件だけ。`stale_ms` の間 `match` に合うものが届かなければ取得失敗 (`ok` が false、値は残る) | `listen` (必須、例 `":5005"`。起動時に bind し、使えなければ起動しない)、`match` (`{"type":"racebox"}` のように、トップレベルの文字列メンバーがこの値のものだけ使う)、`stale_ms` (既定 1000)。`interval_ms` の既定は 100 (他の source の 1000 では玉が 1 秒ごとにしか動かない) |
| `laptimer` | ラップタイム ([下記](#ラップタイム-circuitsjson-の計測線))。`active` `circuit` `status` `lap` `laps` `history` `time` `current` `last` `best` `delta` `flash` と `current_ms` `last_ms` `best_ms` `delta_ms` | `source` (必須、位置を取る `udp` の source)、`circuits` (計測線のファイル。既定は osd-feed.json と同じ場所の `circuits.json`)、`min_lap_s` (既定 20)、`max_distance_km` (既定 10)、`stop_s` (既定 120)、`show_last_s` (既定 5)。`interval_ms` の既定は 100 |
| `http` | GET した JSON オブジェクトのメンバーがキー。**入れ子のオブジェクトは `_` でつないで平らにする** (`{"gps":{"lat":35.6}}` → `.car.gps_lat`。取得前や欠けている時に空文字で済ませるため)。メンバーの値が配列ならそのまま (`{{index .car.list 0}}`)。平坦化後に同じキーになるメンバーがあれば取得エラー。本文が JSON オブジェクトでなければ (配列・数値・文字列・`null`・JSON 以外) `body` (文字列)。`status` は常に HTTP ステータス (同名の JSON メンバーは見えない) | `url` (必須)、`timeout_ms` (既定 3000)、`headers` (`{"Authorization": "..."}`) |

どの source にも **`ok`** (直前の取得が成功した) と **`age_s`** (最後に成功してからの秒数。一度も無ければ -1) が付く。
取得に失敗しても前回の値は残るので、外部データが途切れた時の見せ方はテンプレート側で決める:
`{{if .car.ok}}{{.car.speed}} km/h{{else}}-- km/h{{end}}`。失敗は種類が変わった時と復帰した時だけログに出る
(ファイルの書き込みエラーも同じ)。取得が `timeout_ms` を超えると打ち切られ、その間も他の source と描画は止まらない。

### テンプレートで使える関数

text/template 標準の `printf` `if` `range` などに加えて:

| 関数 | 例 | 結果 |
|---|---|---|
| `bar 幅 値` | `{{bar 30 .tick.pct}}` | `[#########---------------------]` (幅 30、値は 0〜100) |
| `lpad 桁 値` | `{{lpad 5 .mem.free_mb}}` | 右寄せ `   67` |
| `rpad 桁 値` | `{{rpad 8 .clock.hms}}` | 左寄せ |
| `trunc 桁 値` | `{{trunc 10 .car.name}}` | 先頭 10 文字 |
| `mul 値 値` | `{{printf "%3.0f" (mul .rb.speed_mps 3.6)}}` | 掛け算 (小数)。m/s → km/h など。`printf` で桁を決める |

- 行数・桁数を超えた分は切る (prudynt も切るが、こちらで切っておくと何が映るか手元で分かる)。タブは空白、ASCII 以外は `?`
- source がまだ値を持っていないキーは空文字になる (`lpad` などの関数に渡しても同じ。`bar` は 0)。**設定に無い source をテンプレートが参照していると起動時にエラーで止まる** (綴り間違いをその場で見つけるため)
- `http` の JSON の数値は小数として入る (`{{printf "%.0f" .car.speed}}` で整数表示)。`bar` はそのまま受け付ける

### 画像 (ロゴ) を出す

```json
"imagefile": { "png": "/mnt/mmcblk0p1/logo.png", "fit": "contain" }
```

- PNG は Go の `image/png` でデコードし、prudynt の `osd.imagefile` の `width × height` に収めて (アスペクト比を保って縮小、
  拡大はしない、余白は透明、中央配置)、**ヘッダなしの生 BGRA (ストレートアルファ)** に変換して `mv` で置く。透過 PNG の
  アルファはそのまま映像に合成される
- 変換は起動時と、PNG の mtime / サイズが変わった時 (lapcam の OSD タブでロゴをアップロードすると SD の `logo.png` が
  置き換わり、これで気づく)、スロットの大きさが変わった時 (OSD タブで変えると 30 秒以内に追従)。
  1280 × 720 でも起動時 1 回なので softfloat の MIPS でも問題ない
- PNG が読めない (無い、壊れている、大きすぎる: 1 辺 4096 px 超、または 8-bit で約 184 万画素 (16-bit はその半分) 超) 時は
  ファイルを消して非表示にし、ログに 1 回出す。壊れた PNG が置かれたままでも再デコードはしない (同じ中身なら結果を覚えている)。直れば戻る
- 大きい画像は OSD プールが要る (`prudynt-osd.json` の `general.osd_pool_size`。1280 × 720 なら 8192)
- 実測 (720p 配信中、400×400 の PNG、テキスト 3 枚と同時):

  | 状況 | osd-feed の CPU | RSS |
  |---|---|---|
  | 200×200、変化なし | 0.8% | 6.5MB |
  | 1280×720、変化なし | 0.9% | 11.6MB |
  | 1280×720、PNG を毎秒 touch (中身は同じ) | 0.9% | 〃 |
  | 1280×720、PNG の**中身**が毎秒変わる (毎秒デコード + 変換) | 10% | 〃 |

  待機中は PNG とスロットのファイルを stat するだけなので大きさに依らず軽い。毎秒デコードするような使い方 (グラフ等)
  は 200×200 程度の大きさにするか、PNG を経由せず直接 BGRA を描く (将来の拡張) 方が向く

### リモートカメラ: URL から取る画像

画像スロットに `png` の代わりに `url` を書くと、osd-feed がその URL を `interval_ms` ごとに GET し、返ってきた画像 (JPEG、PNG、
非圧縮の PGM / PPM / BGRA。下記) をロゴと同じ経路 (`fit`、`png_box`、G ボールや走行図との同居) で描く。車内の別カメラ (ESP32 のカメラ基板など) の映像を
ワイプのように入れる用途で、prudynt の 4 枚目の画像スロット `imagefile4` がそのために空けてある。lapcam の OSD タブでは
**Remote camera** という要素で、URL と取得回数をそこから設定する (ロゴ・G ボール・走行図とは別に置ける)。

```json
"imagefile4": { "url": "http://192.168.11.113/image?w=320&h=240&fmt=pgm", "interval_ms": 500 }
```

| キー | 既定値 | 意味 |
|---|---|---|
| `url` | (必須) | `http://` か `https://` の URL。そのまま GET する。大きさ・画質・回転・グレー・形式などは送る側のパラメータなので URL に書く。ホストが `xxx.local` なら osd-feed 自身が mDNS で引く (Thingino のリゾルバは `.local` を知らない。答えは 5 分覚え、取得に失敗したら次に引き直す。1 回の問い合わせは最長 1.5 秒) |
| `interval_ms` | 1000 | 取得間隔 (100 以上。prudynt がファイルを見るのが 100 ms ごとなので、それより速くはならない) |
| `timeout_ms` | 3000 | 1 回の GET の待ち時間 |
| `stale_ms` | 10000 | この時間、取得に成功しなければ「止まった映像」扱いにする (0 でしない)。戻れば再び普通に出る |
| `on_stale` | `offline` | `stale_ms` を過ぎた時の見せ方。`offline` = 最後の絵を暗くして **OFFLINE** の文字を重ねる (一度も取れていなければ暗い半透明の箱に OFFLINE)。`hide` = 消す |

- 取得とデコードは描画ループとは別の goroutine で行う。相手が遅くても他のスロットの描画は止まらない。同じ内容が返ってきた時はデコードしない
- 失敗 (接続できない、HTTP エラー、画像でない、4 MB 超) はログに 1 回出し、`stale_ms` までは前の画像をそのまま残す。
  それを過ぎると `on_stale` のとおり (既定は OFFLINE の文字。相手が一度も答えていない時は待たずに OFFLINE の箱を出す)。
  文字は 5×7 のドット (osd-feed が自前で描く。箱に合わせて 4 倍まで拡大、箱が小さすぎれば暗くするだけ)
- **受け付ける形式**: 中身で判定する (Content-Type は見ない)

  | 形式 | 判定 | 備考 |
  |---|---|---|
  | JPEG / PNG | 先頭のマジック | デコードがカメラの CPU を食う (下の実測) |
  | PGM (`P5`、gray8) / PPM (`P6`、RGB24) | 先頭の `P5` / `P6` | 1 行のヘッダ + 生バイト (maxval 255 のみ)。デコード無し。大きさが違えば `fit` で縮める |
  | 生 BGRA (ヘッダ無し) | 長さが箱の `width × height × 4` に一致 | prudynt の形式そのものなので変換も無し。**送る側で箱と同じ `w` `h` を指定する** (違うとエラー) |

  [m5camera-ble-wifi](https://github.com/uzulla/m5camera-ble-wifi) は `/image?w=320&h=240&fmt=pgm` (`ppm` / `bgra` も) でこれらを返す。
- **JPEG のデコードはカメラの CPU で行うので軽くない** (実測、720p 配信中、osd-feed の CPU):

  | 取ってくる画像 | 5 回/秒 | 1 回/秒あたり |
  |---|---|---|
  | 320×240 カラー JPEG (q60、約 2.5 KB) | 22% | 約 4.4% |
  | 320×240 グレー JPEG (`gray=1`) | 8% | 約 1.6% |
  | 160×120 カラー JPEG | 8% | 約 1.6% |
  | 640×480 カラー JPEG | 47% | 約 9% |
  | 320×240 PGM (77 KB) | 13% | 約 2.6% |
  | 320×240 PPM (230 KB) | 18% | 約 3.5% |
  | 320×240 BGRA (307 KB) | 12% | 約 2.3% |
  | 160×120 PGM (19 KB) | 4.5% | 約 0.9% |

  (非圧縮は Mac から毎回違う絵を 10 回/秒で送って測り、5 回/秒に換算)。**このカメラでは受信そのものが高い** (TCP とコピーで
  約 8% / MB/s): 非圧縮はデコードが無い代わりにバイト数が多く、320×240 ではカラー JPEG の半分程度にしかならず、グレー JPEG
  (数 KB) には負ける。効くのは **画素数を減らすこと** で、160×120 なら PGM でもグレー JPEG でも 1 回/秒あたり 1% 前後。
  JPEG の品質 (`q`) はほとんど効かない (ハフマン復号より IDCT と色変換が重い)。
  送る側の都合もある: m5camera は JPEG (センサーの解像度そのまま) なら 0.25 秒で返すが、PGM / PPM / BGRA はセンサーの JPEG を
  一度デコードして作るので 0.6〜2 秒かかり (2026-11-11 実測)、取得回数はそこで頭打ちになる

### RaceBox の G ボールと速度

[esp32-racebox-bridge](https://github.com/uzulla/esp32-racebox-bridge) (RaceBox Mini → BLE → ESP32 → Wi-Fi の UDP ブロードキャスト、
1 件 1 JSON、最大 25 件/秒) の G を 2 枚目の画像スロット (`imagefile2`) に **G ボール**として描き、速度をテキストで出す。ロゴ (`imagefile`) とは別の
スロットなので、位置は lapcam の OSD タブで別々に動かせる。RaceBox は BLE でしかデータを出さず、カメラに BLE は無いので、このブリッジが必須。カメラと ESP32 が同じ
LAN (同じブロードキャストドメイン) にあること。SD カードに最初から入っている `osd-feed.json` はこの構成 (ロゴ + G ボール +
走行図 + 速度) になっている。

```json
{
  "interval_ms": 100,
  "sources": {
    "racebox": { "type": "udp", "listen": ":5005", "match": { "type": "racebox" }, "stale_ms": 500 },
    "obd": { "type": "udp", "listen": ":5006", "match": { "type": "obd" }, "stale_ms": 1000, "interval_ms": 100 }
  },
  "slots": {
    "imagefile": { "png": "/mnt/mmcblk0p1/logo.png" },
    "imagefile2": { "gball": { "source": "racebox", "invert_lateral": true } },
    "textfile3": {
      "template": "{{if and .obd.ok .obd.gear}}{{.obd.gear}} {{end}}{{if and .racebox.ok .racebox.fix_ok}}{{printf \"%3.0f\" (mul .racebox.speed_mps 3.6)}}{{else if and .obd.ok .obd.speed_kmh}}{{printf \"%3.0f\" (mul .obd.speed_kmh 1)}}{{else}}---{{end}} km/h"
    }
  }
}
```

`prudynt-osd.json` (SD) 側は、ロゴを右下に、G ボールをその上に、`textfile3` (速度) をさらに上に置く:

```json
"imagefile": { "enabled": true, "width": 200, "height": 74, "pos_x": -8, "pos_y": -8 },
"imagefile2": { "enabled": true, "width": 160, "height": 160, "pos_x": -28, "pos_y": -90 },
"textfile3": { "enabled": true, "cols": 8, "rows": 1, "scale": 3, "pos_x": -8, "pos_y": -256 }
```

1 枚の画像スロットにロゴと G ボールを両方描くこともできる (`png_box` で PNG の場所を決め、`gball` の `x` / `y` / `size`
で G ボールの場所を決める) が、その場合は 2 つが一緒にしか動かない。

![RaceBox の G ボールと速度](images/osd-gball.jpg)

- **G ボール** (`gball`): 0.5G ごとの輪 (1G は太め) と十字、半透明の円を下絵として 1 回だけ描き、玉 (赤) と軌跡
  (橙、直近の描画 `trail` 回分) を重ねる。玉は「お椀の中の玉」の向き: ブレーキで上、加速で下、右旋回で左。外周を超える G は
  外周に貼り付く
  | キー | 既定値 | 意味 |
  |---|---|---|
  | `source` | (必須) | 値を取る source |
  | `lateral` / `longitudinal` | `g_y` / `g_x` | 横 G (右が +) と前後 G (加速が +) のキー。既定は esp32-racebox-bridge (RaceBox は X が前後、Y が左右) |
  | `invert_lateral` / `invert_longitudinal` | false | 向きを反転。RaceBox の文書は軸の正の向きを書いていない。**RaceBox を傾けて、玉が低い側へ転がるように合わせる** (手元の RaceBox Mini は映像で左右が逆だったので `invert_lateral: true` にしている) |
  | `max_g` | 1.5 | 外周の G (10 まで) |
  | `trail` | 8 | 軌跡の点の数 (0 で無し) |
  | `x` / `y` / `size` | 0 / 0 / 収まる最大 | スロット内の位置と一辺 (px、`size` は 32〜720) |
- **データが来ない間** (`stale_ms` の間 `match` に合う JSON が届かない、値が数値でない) は玉と軌跡を消し、輪だけ残す。
  戻った時に古い軌跡を引きずらない
- **速度はテキスト** (`textfile3`)。esp32-racebox-bridge の `speed_mps` は GPS の速度なので、止まっていても 1〜2 km/h 出ることがある
- **GPS が使えない間は車の車速を出す。** RaceBox のデータが届いていて測位できている (`fix_ok`) 間は GPS の速度、そうでなければ
  [lapcam-dongle](https://github.com/uzulla/lapcam-dongle) が UDP の 5006 番に流す車の値 (`obd` の source) の `speed_kmh`、
  どちらも無ければ `---`。dongle が無くてもそのまま使える (RaceBox が測位できていない間は `---` になる)。車速の細かさは車による
  (ECU に問い合わせる車では 1 km/h 刻み、1 秒に 5 回ほど)。G ボールと走行図は RaceBox の値だけを使う
- **ギアを速度の前に出す** (`3 123 km/h`)。lapcam-dongle が回転数と車速から決めて送る `gear` (`1` `2` … か `N`。文字) を、
  車の値が届いている間 (`.obd.ok`) だけ出す: `{{if and .obd.ok .obd.gear}}{{.obd.gear}} {{end}}`。dongle が無い時や、
  ギア比の表を持たない車のプロファイル (`gear` を送らない) では、今までどおり速度だけになる。ギアの分だけ枠が 2 桁広く要るので、
  付属の `prudynt-osd.json` は `textfile3` の `cols` を 10 にしてある (8 のままだと `3 123 km` で切れる)。
  録画中のログには `car_gear` の列で入る ([下記](#録画中のログ-csv))
  - 前からあるカードでは、`osd-feed.json` の `textfile3` のテンプレートの先頭に上の 1 つを足し、`prudynt-osd.json` の
    `textfile3` の `cols` を 10 にする (lapcam の OSD タブでもよい)。**桁数を変えた後は osd-feed を再起動する**
    (`/etc/init.d/S94osd-feed restart`。osd-feed は枠の桁数を起動時に prudynt から聞き、その幅で切る)
  - 2027-01-02 に実機 (v3.0.0 + この版の osd-feed) で、UDP の 5006 番に `"gear":"3"` を送って `3  60 km/h` と出ること、
    途切れて 1 秒で `--- km/h` に戻ることを見た。dongle と実車では未確認
- **前からあるカードでこれを使う時は、先に `obd` の source を足す。** カードを更新しても、カードにある `osd-feed.json` は
  書き換わらない。順番は次のとおり:
  1. カードを PC に挿し (または ssh で)、`osd-feed.json` の `sources` に上の例の `obd` の行を足す
  2. そのあとで、速度のテンプレートを上の例のものに書き換える (lapcam の OSD タブでも、同じファイルの中でもよい)

  OSD タブは source を足さない。`obd` の source が無いままテンプレートだけを替えると、osd-feed はテンプレートのエラー
  (`nil pointer evaluating interface {}.ok (sources: [...])`) で起動せず、速度だけでなく osd-feed が出す他の表示も出なくなる。
  そうなったら source を足すか、テンプレートを元に戻す
- 負荷 (720p 配信中、RaceBox から 25 件/秒、上の設定): osd-feed **2.65%**、prudynt 7.8% (G ボール無しの 7.25% から +0.5)。
  G ボール無しで同じ 100ms 描画なら osd-feed 1.1%。下げるために効いたこと:
  - 画像は玉と軌跡の周りだけ描き直す。スロット全体 (200×242、189KB) を毎回複製すると、それだけで osd-feed が 8% を超えた
  - JSON は自前の読み取り (`flatjson.go`)。Go の `encoding/json` はこのカメラで RaceBox 1 件 (約 600 バイト) に 3.4ms
    かかり (自前は 0.5ms)、1 秒 25 件をすべて読むと数 % になる。さらに読むのは取得のたびの最新 1 件だけ

### RaceBox の GPS から走行図

同じ esp32-racebox-bridge の緯度・経度を 3 枚目の画像スロット (`imagefile3`) に**走行図**として描く。地図は持たず、走った位置を
点で積み上げるだけ。一周 2〜3 分のサーキットなら、数周 (5〜10 分) 走ると軌跡だけでコースの形になる。古い点は
`points` 個を超えた分から消える (G ボールの軌跡と同じ考え方)。描く範囲は、残っている点の緯度・経度の最小〜最大 (北が上、
縦横同じ縮尺)。位置は lapcam の OSD タブで動かせる。

osd-feed.json の `slots` に足す (source は G ボールと同じ `racebox`):

```json
"imagefile3": { "track": { "source": "racebox" } }
```

`prudynt-osd.json` (SD) 側:

```json
"imagefile3": { "enabled": true, "width": 200, "height": 200, "pos_x": 8, "pos_y": 40 }
```

![RaceBox の GPS から走行図 (右上、ダミーの GPS で 1 周 60 秒のコースを数周)](images/osd-track.jpg)

白い点が走った跡、赤い点が今の位置。データが来ない間 (`stale_ms`) は赤い点だけ消し、走行図は残す。

| キー | 既定値 | 意味 |
|---|---|---|
| `source` | (必須) | 値を取る source |
| `lat` / `lon` | `lat` / `lon` | 緯度・経度 (度) のキー。既定は esp32-racebox-bridge |
| `valid` | `latlon_valid` | これが false の位置は描かない (GPS が測位できていない)。source にこのキーが無ければ全部描く |
| `points` | 6000 | 残す点の数 (36000 まで)。点は描き直しの間隔 (`interval_ms`) ごとに多くて 1 つなので、100ms なら 6000 点で最短 10 分 (下記) |
| `min_move_m` | 3 | 前の点からこれ (m) 未満しか動いていなければ点を足さない。ピットで止まっている間に `points` を使い切らないため (0 で毎回足す) |
| `x` / `y` / `width` / `height` | 0 / 0 / 残り全部 | スロット内の位置と大きさ (px、32 以上) |

- 描く範囲は、はみ出す点が来た時に余白 (幅の 10%) を付けて広げ、古い点が消えて範囲が十分小さくなったら縮める。
  範囲が変わった時だけ全部の点を描き直し、普段は増えた点と消えた点の画素だけ描き直す。範囲は最小でも 100m 四方
- 前の点から 20km 以上離れた位置が来たら (別のサーキットに移った)、それまでの点を捨てて描き直す
- 点は osd-feed のメモリにだけあるので、osd-feed の再起動や、スロットの大きさを変えた時は最初から描き直しになる
- **点を足す頻度**: 描き直し (`interval_ms`、上の例では 100ms) のたびに、その時いちばん新しい位置を 1 つ見る。RaceBox は
  最大 25 件/秒送ってくるが、間の位置は使わない。さらに前の点から `min_move_m` (3m) 未満なら足さないので、速度で変わる。
  100ms で 3m 進むのは時速 108km

  | 速度 | 点の間隔 | 1 秒あたり | 6000 点が残る時間 |
  |---|---|---|---|
  | 時速 150km | 毎回 (約 4.2m) | 10 点 | 10 分 |
  | 時速 100km | 2 回に 1 回 (約 5.6m) | 5 点 | 20 分 |
  | 時速 30km | 4 回に 1 回 (約 3.3m) | 2.5 点 | 40 分 |
  | 停車中 | 足さない | 0 点 | — |

- **点の数と重さ**:
  - 普段の描き直しは点の数に依らず一定 (新しい点を 1 つ描く、いちばん古い点を 1 つ消す、赤い点を動かす)。prudynt が読む
    ファイルもスロットの大きさで決まる (200×200 で 156KB) ので、点の数には関係ない
  - メモリは 1 点 12 バイト (6000 点で 72KB、36000 点で約 430KB) と、描く範囲の画素ごとに 2 バイト (200×200 で 80KB)
  - 点の数に比例するのは、全部の点を描き直す時だけ。起きるのは、車が描く範囲からはみ出した時 (余白を付けて広げるので、
    ほぼ 1 周目だけ) と、古い点が消えて範囲を縮められるようになった時。縮められるかどうかの判定 (100 点ごとに全部の点の
    最小・最大を取る) も点の数に比例するが、整数の比較だけなので軽い
  - 全部の描き直しにかかる時間は点の数を変えて測っていない。上限の 36000 点では、1 周目に数十ミリ秒の描き直しが
    時々起きる可能性がある (見込み)。普段の使い方なら既定の 6000 点で足りる
- 負荷 (720p 配信中、RaceBox 形式のダミーを 20 件/秒、上の G ボール・速度と同時、200×200): 走行図ありで osd-feed **4.5%**、prudynt 10.0%、
  走行図なしで osd-feed 3.4%、prudynt 9.1%。走行図の分は合わせて約 2%。osd-feed は増えた点と動いた赤い点の周りしか
  描き直さないが、赤い点が毎回動くので、スロットのファイル (156KB) は毎回書き直され、prudynt はそれを毎回読む

### ラップタイム: circuits.json の計測線

RaceBox の位置が**計測線**を横切った時刻からラップタイムを出す。計測線はサーキットごとに 1 本、専用のファイル
`circuits.json` (SD カードの osd-feed.json と同じ場所) に書いておく。近く (`max_distance_km` 以内) にあるサーキットの
計測線を全部見張り、**最初に横切った線のサーキット**を使うので、現地で選ぶ操作は無い。同じ敷地に本コースと
ショートコースがあっても、走った方の線で決まる。コース図の情報は要らない (線の両端だけ)。

SD カードに最初から入っている `circuits.json` (`firmware/sdcard/circuits.json`) には富士スピードウェイの 2 本が入っている。
走るサーキットを書き足す:

```json
{
  "circuits": [
    {
      "name": "FUJI",
      "line": [[35.3722789, 138.9269493], [35.3720687, 138.9271563]],
      "heading_deg": 51
    },
    {
      "name": "FUJI SHORT",
      "line": [[35.3750202, 138.9373667], [35.3749859, 138.9371842]],
      "heading_deg": 167
    }
  ]
}
```

| キー | 既定値 | 意味 |
|---|---|---|
| `name` | (必須) | サーキットの名前。`.lap.circuit` とログに出る。OSD に出すなら ASCII で |
| `line` | (必須) | 計測線の両端 `[[緯度, 経度], [緯度, 経度]]` (度)。コースの左右の端に 1 点ずつ。地図アプリで読み取るか、走行ログから決める。長さは 1〜1000 m。**ピットレーンにかからない長さにする** (かかると、ピットレーンを通った周も 1 周に数える) |
| `heading_deg` | なし | 線を横切る時の進行方向 (度。北が 0、東が 90。おおよそでよい)。書くと、この向き (±90 度未満) の通過だけ数える。書かなければどちら向きでも数える |
| `min_lap_s` | source の `min_lap_s` | このサーキットだけ変える時に書く (下記) |

線の位置は公式のコントロールラインと同じでなくてよい: 同じ線を 2 回通る間の時間なので、線がコースのどこにあっても
1 周のタイムは変わらない (変わるのは計測が始まる場所だけ)。直線の、速度が高くてピットレーンと離れている所が向く。

**付属の富士の 2 本の出どころ** (2026-12-30):

- `FUJI` (本コース): AiM のロガーのコースデータ (`Fuji GP`) にある計測点 35.3721878, 138.9270390 を通り、そこでの進行方向
  (51 度。実走ログと OpenStreetMap のコース中心線が一致) に直角な 30 m の線。進行方向に向かって左へ 13 m、右へ 17 m。
  ピットレーン (右へ約 23 m) にはかからない
- `FUJI SHORT` (ショートサーキット): **公式のコントロールラインの位置は調べがつかなかったので、ホームストレートの中ほどに
  置いた線** (実走ログの走行ラインから。進行方向 167 度に直角な 17 m、左へ 10 m、右へ 7 m)。ピットレーンが走行ラインの
  右 10 m ほどと近いので、右側は短くしてある
- 確かめ方: 実走のログ (25 件/秒) を osd-feed の計測に流した。本コースは同じ走行の AiM のラップ (2:14.025 / 2:13.798 など 8 周) と
  5〜8 ms の差。本コース 5 走行 74 周、ショート 3 走行 159 周で、極端に短い周や長い周 (余分な通過や数え落としの跡) は出なかった (ピットに入った周と出た周は下記のとおり数えない)。
  ただし走行ラインは 1 人分なので、**線の端ぎりぎり (特にショートの右端) を通った時に数え落とす可能性は残る**

osd-feed.json 側は、位置を取る `udp` の source を指す `laptimer` の source を足し、テキストのテンプレートから参照する
(付属の osd-feed.json には `lap` という名前で入っていて、`textfile` のテンプレートが下のものになっている。
lapcam の OSD タブでは **Laptime** という名前の枠で、既定で有効 (36 桁 × 7 行: 1 行目、過去 5 周、ベストの周)。前からあるカードで 6 行のままだと、ベストが過去 5 周より前の周になった時にその行が切られて出ない (OSD タブで Laptime の行数を 7 にする)。近くにサーキットが無い間は中身が空なので、枠ごと映らない。
これは新しく作ったカードの話で、前からあるカードは [足すものがある](getting-started.md#前からあるカードでラップタイムを出す)):

```json
"sources": {
  "racebox": { "type": "udp", "listen": ":5005", "match": { "type": "racebox" }, "stale_ms": 500 },
  "lap":     { "type": "laptimer", "source": "racebox" }
},
"slots": {
  "textfile": {
    "template": "{{if .lap.active}}LAP:{{.lap.lap}} {{lpad 7 .lap.current}} L:{{.lap.last}} B:{{.lap.best}}\n{{.lap.history}}{{end}}"
  }
}
```

```
LAP:0  OUTLAP L:-:--.-- B:-:--.--     アウトラップ (計測線を通るまで)

LAP:8  0:47.3 L:1:23.45 B:1:22.98     今の周の番号、今の周の経過、直前の周、ベスト
#7 1:23.45                            過去 5 周 (新しい順)
#6 1:22.98
#5 1:24.10
#4 1:23.02
#3 1:25.77
```

| `laptimer` の設定 | 既定値 | 意味 |
|---|---|---|
| `source` | (必須) | 位置を取る `udp` の source の名前。キーは esp32-racebox-bridge のもの (`lat` `lon` `latlon_valid` `itow` `speed_mps`) |
| `circuits` | osd-feed.json と同じ場所の `circuits.json` | 計測線のファイル |
| `min_lap_s` | 20 | 前の通過からこれ (秒) 未満の通過はラップにしない (同じ線を続けて踏む、短い周回路での誤検出よけ) |
| `max_distance_km` | 10 | 計測線の中点がこれより遠いサーキットの線は見張らない |
| `stop_s` | 120 | これ (秒) 続けて止まっていたら (時速 7 km 未満)、走っていた周を打ち切る (下記。0 で打ち切らない) |
| `show_last_s` | 5 | 通過後に `flash` が true でいる秒数 |

| テンプレートの値 | 例 | 意味 |
|---|---|---|
| `.lap.active` | `true` | 近くにサーキットがある (`status` が `ready` か `timing`)。上のテンプレートはこれで全体を出し分けている |
| `.lap.circuit` | `FUJI` | 使っているサーキットの名前。最初に計測線を通るまでは空 |
| `.lap.status` | `timing` | `nocircuits` (circuits.json が無い・空・読めない。理由はログ) / `nofix` (まだ測位できていない) / `far` (`max_distance_km` 以内にサーキットが無い) / `ready` (計測線を通るのを待っている: アウトラップ) / `timing` (計測中) |
| `.lap.lap` | `5` | 今走っている周。計測していない間 (アウトラップ、ピット) は計り終えた周の数 |
| `.lap.laps` | `4` | 計り終えた周の数 |
| `.lap.history` | `#06 1:23.45 +0.47`<br>`#05 1:22.98 BEST` | 過去 5 周を新しい順に、1 行に 1 周 (周の番号、タイム、ベストとの差 (秒)。無ければ空)。ベストの周は差の代わりに `BEST`。ベストが過去 5 周より前の周になったら、その周を過去 5 周の下の行として出し続ける (枠は 7 行要る)。同じタイムの周があれば先の周がベスト。周の番号は 0 で埋めて桁をそろえる (2 桁、100 周からは 3 桁) |
| `.lap.current` | `0:47.3` | 今の周の経過 (分:秒.1/10。計測していない間 (アウトラップ、止まった後) は `OUTLAP`) |
| `.lap.last` / `.lap.best` | `1:23.45` | 直前の周 / いちばん速い周 (分:秒.1/100。無ければ `-:--.--`) |
| `.lap.delta` | `-0.53` | 直前の周と、**それまでの**ベストとの差 (秒)。2 周計るまでは空 |
| `.lap.flash` | `true` | 計測線を通ってから `show_last_s` の間だけ true |
| `.lap.time` | | 大きく出す用: `flash` の間は `last`、それ以外は `current` |
| `.lap.current_ms` など | `47312` | `current_ms` `last_ms` `best_ms` `delta_ms`: 同じ値をミリ秒の数値で |

- **サーキットの選び方**: 計測線の中点が `max_distance_km` 以内にあるサーキットの線を全部見張り (1 秒ごとに選び直す)、
  線を横切ったら、その線のサーキットに決める。その後で別のサーキットの線を横切れば、そちらに切り替える (ラップの記録は
  最初から)。全部の線から `max_distance_km` を超えて離れても記録を捨てる。
  **同じ舗装を走る 2 つのコースで線の場所だけが違うと、1 周の間に両方の線を踏んで毎周切り替わってしまう**ので、
  そういうコースは走る方だけを書く (富士の本コースとショートサーキットは別の舗装なので両方書いておける)
- **アウトラップとインラップ**: 最初に計測線を通るまで (アウトラップ) は計らない。計測中に `stop_s` (120 秒) 続けて止まると
  (ピットに入った、コース外で止まった)、走っていた周 (インラップ) は打ち切って、また計測線を通るのを待つ。これが無いと、
  インラップ + 停車 + 次のアウトラップが長い 1 周になる。ラップ数とベストは残る。ピットレーンを止まらずに通り抜けた時は、
  線がピットレーンにかかっていなければ、その周と次の周がつながった 1 周になる
- **計り方**: 通過は「前の位置から今の位置への線分が計測線と交わった」ことで見つけ、時刻はその 2 点の GPS 時刻
  (`itow`、ミリ秒) を交点の位置で按分する。Wi-Fi の到着時刻は揺れるので計測には使わない (走行中の表示を進めるのにだけ使う)。
  このために `udp` の source に届いた位置を**全部** (最大 25 件/秒) 見る (G ボールや走行図は描き直しのたびの 1 件だけ)
- **精度**: 25 件/秒・時速 150 km なら位置の間隔は約 1.7 m (40 ms)。按分するので、1/100 秒の桁は GPS の位置の誤差
  (RaceBox Mini で数十 cm〜1 m 程度) で決まる。上のとおり、同じ GPS データでは AiM のラップと 5〜8 ms の差。
  カメラ実機 (UDP で受けて OSD に出すまで) での実走の確認はまだ
- **データが途切れた時**: 2 秒を超えて位置が届かなかった区間では通過を探さない (間を結ぶ線分はコースを突っ切るので、
  通っていない計測線と交わることがある)。その間に計測線を通っていれば、その周は次の周とつながって 2 周分の長さになる。
  走行中の表示は途切れている間もカメラの時計で進む
- 記録 (ラップ数、ベスト) は osd-feed のメモリにだけあり、osd-feed の再起動 (OSD タブでテンプレートを保存した時も) で消える。
  各周は `logread | grep laptimer` に残る (`laptimer: FUJI: lap 3 2:13.80 (best 2:13.56)`)
- circuits.json を書き換えたら `service restart osd-feed`。書き間違い (知らないキー、緯度と経度が逆、線が長すぎる等) は
  起動時にログに出て `status` が `nocircuits` になる (OSD の他の部分は止めない)
- 負荷はカメラ実機では未計測。増えるのは届いた JSON を毎件読む分で、1 件 0.5 ms (上の実測) × 25 件/秒 = 約 1% の見込み

### 録画中のログ (CSV)

カメラが SD カードに録画している間 ([recording.md](recording.md))、RaceBox のデータを 1 件 1 行の CSV にして、録画の隣に書き出す。
[lapcam-dongle](https://github.com/uzulla/lapcam-dongle) や [esp32-racebox-bridge](https://github.com/uzulla/esp32-racebox-bridge) が
UDP で流しているものをカメラ側で保存するので、SD カードの無い dongle でもログが残る。SD カードに最初から入っている `osd-feed.json` で有効になっている。

```json
"log": { "source": "racebox", "car": "obd" }
```

```text
# lapcam log (osd-feed). One row per RaceBox data message received over UDP while the camera records, t_ms = ms since the recording started (spaced by the GPS time of the rows)
# ...
t_ms,utc,fix,sats,lat,lon,alt_m,speed_kmh,heading_deg,hacc_m,acc_x,acc_y,acc_z,gyro_x,gyro_y,gyro_z,batt,charging,car_rpm,car_speed_kmh,...
94,2026-12-31T09:40:35.240Z,3,14,35.3722789,138.9269493,580.456,100.00,51.12345,0.512,0.012,-0.345,1.001,0.12,-3.45,6.78,90,1,3250,99.5,...
```

- **列**: `charging` までの 18 列は esp32-racebox-bridge の SD ログと同じ名前・同じ順・同じ単位で、
  [circuit-log-viewer](https://github.com/uzulla/circuit-log-viewer) でそのまま読める。違いは小数の桁数だけ (送られてきた数字をそのまま書くので、
  高度・方位・水平精度の桁が多い)。`speed_kmh` は `speed_mps` × 3.6 を小数 2 桁、`utc` はミリ秒まで (時刻が確定する前は空)
- **車の値**: `car` を書くと、その後ろに `car_<キー>` の列が付く。値はその行の時点でいちばん新しいもの (1.5 秒より古ければ空。車が出していない値も空)。
  既定の列は `rpm` `speed_kmh` `pedal_pct` `throttle_pct` `load_pct` `boost_kpa` `map_kpa` `coolant_c` `oil_c` `intake_c` `lambda` `maf_gps`
  `fuel_lph` `fuel_l` `batt_v` `gear` (lapcam-dongle の `type: "obd"` のメンバー)。`gear` は dongle が回転数と車速から決めた今のギアで、
  `1` `2` … か `N` (数字ではなく文字。ギア比の表を持つ車のプロファイルでだけ出る。無ければ空)。古いログとの並びを変えないよう、最後の列にしてある。`car_keys` で選び直せる (英数字と `_` の名前、64 個まで)
- **ファイル**: 録画 1 回につき 1 本。その録画の最初の MP4 と同じフォルダ・同じ名前で、拡張子が `.csv`
  (`recordings/2026/12/31/16-14-12.csv`。名前は prudynt が録画中に置く `/run/prudynt/mp4ctl-ch*.active` の `path=` から取る)。
  1 分ごとに MP4 が替わっても CSV は続く。最初の行が届いた時に作るので、RaceBox のデータが来ていない録画には作られない。同じ名前が既にあれば `-2`、`-3` を付ける
- **`t_ms`** は録画が始まって (上の印のファイルができて) からの経過ミリ秒。**行の間隔は、行の中の GPS の時刻 (`utc`) の間隔と同じ** (25 件/秒なら 40 ms ずつ)。
  Wi-Fi はデータグラムをまとめて届ける (数件が数 ms のうちに届き、次は 80〜90 ms 後) ので、届いた時刻をそのまま書くと、ビューアが `t_ms` から
  速度の変化 (加速度) を計算できない (2027-01-01 の実走のログで、前後 / 左右の G が出なかった)。GPS の時刻を持つ最初の行で 2 つの時計を
  結び、そこからは GPS の時刻のとおりに進める。だから映像とは、その 1 件が届くのに遅れた分だけずれる (実測で普通 0.1 秒、最大 0.3 秒ほど)。
  GPS の時刻がまだ無い行は届いた時刻。GPS の時刻と届いた時刻が 2 秒以上離れたら結び直す。`t_ms` は戻らない。カメラの時計ではなく
  経過時間で数えるので、録画中に時計が合わされても (起動直後の NTP) 飛ばない。時刻は `utc` (RaceBox の GPS の時刻) を見る
- **録画しているかは 0.1 秒ごとに見る。** 録画の印が 2 秒見えなければ終わりとしてファイルを閉じる。印が消えた後に届いた行は書かない
- **1 秒ごとにカードへ書き切る** (flush と fsync)。電源が急に切れても、失うのは最後の 1 秒ほど
- **Wi-Fi で届かなかった分は行が抜ける。** esp32-racebox-bridge 自身の SD ログは受けたものを直接書くので抜けないが、こちらは UDP 越しなので、
  届かなかったデータグラムの行は無い (`t_ms` の間隔が 40 ms より開く)。自宅の Wi-Fi で机の上に置いた実測 (2026-12-31、60 秒) では 1402 行
  (25 件/秒なら 1500 行) で、開いた間隔は最大 0.3 秒だった
- **動画との時刻合わせ**: 60 秒の録画 (結合後 60.23 秒) で最後の行の `t_ms` は 60212 だった。`t_ms` の 0 と映像の最初のフレームがどれだけ
  ずれているかは測っていない
- **負荷** (カメラ実機、10 秒平均を 3 回、ラップタイムありの設定): 録画していない時 3.8〜4.2%、録画してログを書いている時 4.2〜4.5%。
  録画していない間は、ログのためにデータグラムを読むことはしない
- **大きさ**: 60 秒で約 200 KB (1 時間で約 12 MB)。録画は 1 時間で約 480 MB
- **古いログの片付け**: カードがいっぱいになると Thingino の `recordmgr` が古い動画から消すが、CSV は消さない。そのままだと日付のフォルダが
  空にならず溜まり続けるので、osd-feed が起動時と録画が終わるたびに、**動画が 1 本も残っていない日のフォルダにある `.csv` を消す**
  (`%Y/%m/%d` の形のフォルダだけを見る。動画が 1 本でも残っている日のログは残す)
- lapcam の Recordings タブでは、MP4 を消すと同じ名前の CSV も消え、zip でダウンロードすると同じ名前の CSV も入る。
  PC でつなぐ `tools/concat-recordings.sh` は CSV を出力の隣に `rec-….csv` として写す ([recording.md](recording.md#1-本につなぐ-toolsconcat-recordingssh))
- **前からあるカード**では `osd-feed.json` に `log` が無いので書かれない。使うには `osd-feed.json` に上の `log` の行を足して
  `service restart osd-feed` (`car` を書くなら、その名前の `udp` source が `sources` にあること。無ければ起動時にエラーになる)

### カメラの時計を GPS で合わせる

カメラは電源を切ると時計が止まり、次に入れた時は古い時刻から始まる (NTP で合うまで)。サーキットにはネットワークが無いので、
そのままだと映像の日時も録画のフォルダ名も古い日付になる。`clock` を書くと、RaceBox の GPS の時刻でカメラの時計を合わせる。

```json
"clock": { "source": "racebox" }
```

- **合わせるのは、時計が `min_diff_s` (既定 2 秒) 以上ずれている時だけ。** NTP が効いていれば時計は合っているので何もしない
  (ネットワークがあるかは調べない)。合わせた後 1 分は合わせ直さない
- **使う時刻**: RaceBox が「確かな時刻」と言っているもの (`time_valid`。`time_confirmed` を送る機器ではそれも true)。続けて 5 件が
  同じずれを示した時に合わせる (1 件だけの遅れたデータや壊れたデータでは動かさない)
- **精度**: データが Wi-Fi で届く遅れの分、0.1〜0.3 秒ほど遅れる。日時の表示とファイル名には足りる
- **合った瞬間に映像の日時が飛ぶ。** 録画は起動直後に始まり、RaceBox が時刻を得るのはその後なので、**最初の 1 分のファイルは古い日付の
  フォルダに入る** (NTP で合う時と同じ)。次のファイルからは正しい日付になる。`tools/concat-recordings.sh` は、ファイルの更新時刻が
  カメラの書いたままなら (SD カードから読む、tar や `scp -p` でコピーした) 古い日付のファイルも同じ録画につなぐ
  (出力の名前は最初のファイルの古い日時になる)。更新時刻が残っていないコピーでは、日付が飛んだ所で分かれ、最初の 1 分が別の出力になる
- ラップタイム (GPS の時刻で計る) と CSV ログ (経過時間と GPS の時刻で数える) は、時計が飛んでも変わらない
- ログ: `clock: set from GPS: 2027-01-01 03:00:00Z (was 2026-11-29 06:12:55Z, +2840825.0 s)`
- **前からあるカード**: `osd-feed.json` に上の 1 行を足す (`racebox` は RaceBox の `udp` source の名前)。無ければ今までどおり合わせない

### 外部データを足す

`http` source を書き足すだけで、テンプレートから参照できる:

```json
"car": { "type": "http", "url": "http://192.168.11.5/status.json", "interval_ms": 2000, "timeout_ms": 1500 }
```

新しい種類の source (シリアル、MQTT、…) は `device/osd-feed/source.go` の `Source` インタフェース
(`Poll(ctx) (Values, error)`) を実装して `sourceTypes` に登録し、`build.sh` で作り直す。ループ内で浮動小数点の計算を多用しない
(MIPS 向けはソフトウェア浮動小数点でビルドしている)。

## 計測

720p 配信中の Wyze Cam v3 (load average 1.6、prudynt + ffmpeg が動いている状態) で、設定例 (250ms 描画、tick は 100ms、
スロット 2 つ) を 15 分 + 追跡 5 分:

| 項目 | 値 |
|---|---|
| CPU | **0.8%** (15 分で 7.3 秒。その後も 1 分あたり約 0.5 秒で一定) |
| RSS | 起動直後 4.6MB → 15 分で **8.0MB** で頭打ち (その後 5 分で +8KB)。Go の GC がヒープを 2 倍まで育ててから止まる分で、リークではない |
| 書き込み | tick が変わる 100ms ごとの描画のうち、内容が変わった時だけ (実質 4 回/秒) |
| バイナリ | 8.3MB (net/http、text/template 込み。SD カード上) |

比較: 同じ処理を busybox sh で書くと CPU 1.4% (fork 分を除く) / RSS 0.5MB、C なら CPU・RSS ともこの数分の 1 になる見込み。
このカメラで問題になる量ではないと判断して Go にした (経緯は ISSUE #35)。
