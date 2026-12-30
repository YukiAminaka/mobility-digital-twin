## 全体の処理の流れ

```text
車載デバイス
  ↓ UDP
SORACOM Air
  ↓
SORACOM Funnel
  ↓
AWS IoT Core
  ↓ MQTT over Websocket
リアルタイム処理サーバ ECS
  ↓ WebSocket
シミュレータ / Unity + PLATEAU
```

Funnel（UDP）の代わりに、デバイスから SORACOM Beam の MQTT エントリポイント（`beam.soracom.io:1883`）へ publish し、
Beam から AWS IoT Core へ転送する経路も試せる。仮想デバイスでの試し方は [virtual_device/README.md](virtual_device/README.md) を参照。

### それぞれの役割

```text
SORACOM Funnel
  デバイスからのUDPデータをAWSへ転送

AWS IoT Core
  Funnelとサーバ間のpub/subのためのMQTTブローカを提供

ECS
  WebSocketサーバを配置

WebSocketサーバ
  シミュレータ側へリアルタイム配信

```


## デバイスからの送信データ

デバイスは `telemetry.v1.Telemetry` を Protocol Buffers でシリアライズしたバイト列をそのまま UDP で送る。
デバイスの識別子はペイロードに含めず、SORACOM Funnel が転送先トピックの末尾に付ける IMSI
（`bicycle/telemetry/<IMSI>`）で表す。.protoファイルから生成される Go のコードは `gen/telemetry/v1` にある。

| フィールド | 型 | 内容 |
|---|---|---|
| `sequence` | `uint32` | 送信ごとにインクリメントする通し番号 |
| `timestamp_ms` | `uint64` | GNSS 時刻から得た Unix ミリ秒。時刻未確定なら 0 |
| `lat_e7` | `sint32` | 緯度（度 × 1e7） |
| `lon_e7` | `sint32` | 経度（度 × 1e7） |
| `siv` | `uint32` | 捕捉衛星数 |
| `roll` | `float` | ロール角（度） |
| `pitch` | `float` | ピッチ角（度） |
| `heading` | `float` | 進行方向（度）。真北 0、時計回り、0〜360。低速時や `fix_ok` が false の間は最後の値を保持 |
| `speed` | `float` | 速度（m/s）。`fix_ok` が false のときは 0 |
| `fix_ok` | `bool` | 位置・速度が現在の有効な測位かどうか。false のとき `lat_e7` / `lon_e7` は最後に測位できた位置（一度も測位できていなければ 0） |

値の例（protobuf のテキスト形式）:

```text
sequence: 12345
timestamp_ms: 1720000000000
lat_e7: 350000000
lon_e7: 1390000000
siv: 12
roll: -1.456
pitch: 250.001
heading: 90.0
speed: 4.2
fix_ok: true
```

WebSocket でシミュレータへ配信するデータ（`mdt.v1.RiderState`）と変換方法は
[internal/README.md](internal/README.md) を参照。
