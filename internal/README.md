# WebSocketサーバー

`github.com/coder/websocket` を使用し、`/ws` に接続した Unity などへ
自転車の状態を Protocol Buffers でシリアライズしたバイナリメッセージとして配信する。
データソースは MQTT ブローカ（本番は AWS IoT Core、ローカルは Mosquitto）。
`mqtt.Subscribe` が `MQTT_TOPIC`（例: `bicycle/telemetry/#`）を購読し、
SORACOM Funnel が転送した `telemetry.v1.Telemetry` を `RiderState` に変換して配信する。
ローカルでは `cmd/funnel-sim` が Funnel と同じ形のメッセージを Mosquitto へ publish する。

```text
AWS IoT Core / Mosquitto
                         │ telemetry.v1.Telemetry (トピック: bicycle/telemetry/<IMSI>)
                         ▼
              mqtt.Subscribe(ctx, conf, hub)
                         │ *mdtv1.RiderState
                         ▼
                  Hub.Broadcast(state)
                         │
                ┌────────┴────────┐
                ▼                 ▼
         Client.enqueue    Client.enqueue
                │                 │
         Client.WriteLoop  Client.WriteLoop
                │                 │
             Unity A           Unity B
```

## 配信するデータ

1つの WebSocket バイナリメッセージに `mdt.v1.RiderState` を1つ入れる。
定義は [proto/mdt/v1/rider.proto](../proto/mdt/v1/rider.proto)、Go のコードは
`buf generate` で `gen/mdt/v1` に生成する。

| フィールド | 型 | 内容 | `Telemetry` からの変換 |
|---|---|---|---|
| `rider_id` | `string` | 自転車の識別子。例: `440100000000001` | トピック末尾の IMSI |
| `timestamp` | `int64` | Unix ミリ秒 | `timestamp_ms`。0（GNSS 時刻未確定）なら受信時刻 |
| `latitude` | `double` | 緯度 | `lat_e7 / 1e7` |
| `longitude` | `double` | 経度 | `lon_e7 / 1e7` |
| `speed` | `double` | 速度（km/h） | `speed`（m/s）× 3.6 |
| `heading` | `double` | 進行方向（度） | `heading` |
| `fix_ok` | `bool` | 位置・速度が現在の有効な測位かどうか。false のとき緯度経度は最後に測位できた位置 | `fix_ok` |
| `sequence` | `optional uint32` | デバイスが送信ごとに振る通し番号。遅延計測でサーバーと Unity のログを突き合わせるのに使う。デバイスの `Telemetry.sequence` は optional ではないので、今は常に値が入る（送られなかった場合と 0 は区別できない） | `sequence` |

MQTT のメッセージは、`Telemetry` の protobuf のバイト列そのもの（Funnel の「ペイロードのみ転送する」が ON、または SORACOM Beam の MQTT エントリポイントから転送されたもの）と、
Funnel がメタデータを付けた JSON（同 OFF）のどちらでも受け付ける。先頭が `{` なら JSON とみなし、`payloads`（Base64 の文字列）をデコードして protobuf として読む。
`Telemetry` の protobuf は先頭が `{`（15番フィールドの group）にならないので、この見分け方で取り違えない。
JSON の `timestamp`（Funnel がデータを処理した時刻）は遅延計測に使い、ほかのメタデータは使わない。`rider_id` はどちらの場合もトピックの末尾から取る。

`fix_ok` が false で `lat_e7` / `lon_e7` がともに 0（一度も測位できていない）のレコードは、配信する位置がないので配信しない。
デコードできないメッセージはログに出して捨てる。
緯度経度から Unity 座標への変換は Unity 側（PLATEAU SDK）で行う。
`Broadcast` した `*mdtv1.RiderState` は全接続で共有するため、渡した後に変更しない。

## ログ

`cmd/websocket-server` は起動時に slog の JSON ハンドラーを既定のロガーにし、標準出力へ1行1件の JSON でログを出す。
`log.Printf` などの既存のログも INFO として同じ形式で出る。
`LOG_LEVEL` を `warn` 以上にしても障害の原因が残るよう、MQTT の購読失敗・起動できない設定のエラー・サーバーの異常終了は ERROR、
MQTT の接続・切断・デコードの失敗は WARN で出す。
HTTP のアクセスログ（`/healthz` を除く）も slog で出し、4xx は WARN、5xx は ERROR にする。
`/ws` は WebSocket の接続が切れたときに出るので、`latency` は接続していた時間になる。

出力する最低レベルは環境変数 `LOG_LEVEL`（`debug` / `info` / `warn` / `error`、既定は `info`）で決める。
ECS では Terraform の `websocket_log_level`（dev 環境の変数、既定は `info`）で設定する。
ECS サービスはタスク定義の変更を無視する（`ignore_changes = [task_definition]`）ので、apply では新しいリビジョンが作られるだけで、動いているタスクは変わらない。
apply のあとで Deploy ワークフローを手動実行（`workflow_dispatch`）すると、最新のリビジョンでタスクが入れ替わる。
計測が終わったら `info` に戻して同じ手順を行い、タスクが入れ替わったことを確かめる（`debug` のままだと IMSI と時刻が CloudWatch Logs に出続ける）。

### 遅延計測のログ

`LOG_LEVEL=debug` のときだけ、`msg` が `measurement` のログを出す。
`timestamp_ms` はそのイベントが起きた時刻（Unix ミリ秒）で、どの時刻かは `event` で区別する。
実験後に `rider_id` と `sequence` で突き合わせ、区間ごとの遅延を求める。

| `event` | 出す場所 | `timestamp_ms` | ほかの項目 |
|---|---|---|---|
| `mqtt_received` | MQTT のメッセージを受け取ってデコードできたとき（配信しないレコードも含む） | t₂: 受信直後（デコード前） | `sequence`、`measured_at_ms`（t₀: デバイスの `timestamp_ms`）、`timestamp_valid`（`measured_at_ms` が 0 でないか）、`fix_ok`、`funnel_timestamp_ms`（t_f: Funnel がデータを処理した時刻。メタデータ付きの JSON で届き、`timestamp` が 0 でないときだけ） |
| `mqtt_decode_failed` | デコードに失敗したとき（JSON の形が想定と違うときを含む） | 受信直後 | `payload_bytes`、`error`。`sequence` は読めないので出さない |
| `ws_write_start` | WebSocket への書き込みが終わったとき（成功・失敗とも） | t₃: 書き込みを始める直前 | `sequence`、`result`（`ok` / `error`）、失敗時は `error` |

SORACOM から AWS までの遅延は t₂ − t_f で求める。t_f は Funnel が受け取ってすぐの時刻とみてよく（仮想デバイスでは t₀ との差が 10 ms 前後だった）、
デバイスから Funnel までの通信を除いて測れる。`funnel_timestamp_ms` を出すには、Funnel の「ペイロードのみ転送する」を OFF にする。
`timestamp_valid` が false のレコードは、`measured_at_ms` を t₀ として使わない（配信時は受信時刻で代用しているが、計測時刻ではない）。
同じ自転車の未送信の状態は新しい状態で置き換えられるので、`mqtt_received` はあるが `ws_write_start` がないレコードがある。
接続ごとに `ws_write_start` が出るので、計測中に接続する Unity は1台にする。
デバイス（device-sim を含む）の `sequence` は起動するたびに 0 から振り直され、`rider_id`（IMSI）は変わらない。
デバイスが再起動したら計測を分け、別の起動のログと突き合わせないようにする。

## Hub の接続管理

- `Register(client)` は接続を登録し、停止中なら `false` を返す。
- `Unregister(client)` はハンドラの後片付け完了時に接続を削除する。
- `Broadcast(state)` は各接続の送信待ち状態を更新する。ネットワーク送信は待たない。
- `Shutdown(ctx)` は新規登録を拒否し、全接続の終了通知とハンドラ終了を待つ。

登録・配信・停止判定を Mutex で保護するため、`Hub.Run()` は不要。
登録と停止開始の競合でも、接続が終了処理の対象から漏れないようにする。
チャネルを外部へ公開せず、送信とチャネルの close が競合する操作を避ける。

## 遅いクライアントへの対応

各 Client は最大32個の異なる RiderID の未送信状態を保持する。
同じ RiderID の状態が届くと、その RiderID の未送信状態を最新の到着データで置き換える。
別の RiderID の送信順は維持する。32台を超えた場合は、最も古くから待っている
RiderID の状態を破棄して新しい RiderID を追加する。

すでに送信を開始したメッセージは置き換えない。
全更新の配送や保存を保証するキューではないため、履歴保存は別途実装する。
32台を超える状態を欠落なく扱う必要があれば、上限や配信の分割方法を見直す。

## 接続監視

`Client.WriteLoop(ctx)` は接続ごとに一度だけ実行する。

- 専用の読み取り処理が相手からの Ping・Pong・Close を処理する。
- サーバーは30秒ごとに Ping を送り、Pong を最大5秒待つ。
- メッセージの書き込みは1回あたり最大5秒で打ち切る。
- 接続終了や Context の取り消しで書き込みループを終了する。

現在の `/ws` は送信専用。クライアントから通常のデータメッセージを受信すると
`StatusPolicyViolation (1008)` で切断する。
将来、操作コマンドなどを受け付ける場合は、受信処理にメッセージの振り分けを追加する。
使用中の v1.8.15 では `CloseRead` がデータ受信時に自分の終了を待つため、
読み取り処理の起動と終了待ちは Client 内で管理している。

## 終了処理

`server.Run(ctx context.Context, conf *config.Config)` は SIGINT・SIGTERM または引数の Context の取り消しで終了する。
HTTP サーバーの起動失敗時も、MQTT の購読を停止してエラーを返す。
MQTT の購読を始められなかったとき（`MQTT_SERVER_URL` の誤りなど）も、`mqtt.Subscribe` はプロセスを終了させずにエラーを返し、
`server.Run` は以下の手順で停止してからそのエラーを返す。`cmd/websocket-server` はそれを ERROR で出して終了コード 1 で終わる。

1. MQTT の購読を停止し、ブローカから切断するのを待つ。
2. Hub を停止状態にし、新規登録を拒否する。`/ws` は停止中に HTTP 503 を返す。
3. 既存の接続へ `StatusGoingAway (1001)` を並行して送信する。
4. 接続の後片付けを待ち、HTTP サーバーを停止する。

終了処理全体の期限は5秒。応答しない接続は読み取り Context を取り消して切断する。
WebSocket 接続は `http.Server.Shutdown` の管理対象外のため、Hub が別途終了させる。
Upgrade と停止開始が重なり、登録を拒否された接続も直ちに閉じる。

## 検証

```sh
go test -race ./...
```

最新状態への置換、キュー上限、Ping/Pong、送信・Pingのタイムアウト、
Close 通知、終了期限、新規接続と終了処理の競合を検証する。
テストにはローカル TCP ポートを開く権限が必要。
