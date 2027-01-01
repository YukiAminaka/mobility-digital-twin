## 仮想デバイス

実機（Wio LTE）の代わりに [`cmd/device-sim`](../cmd/device-sim/main.go) を動かし、走行データをSORACOM Arcを経由して送信します。
送信方法は環境変数 `TRANSPORT` で選びます。既定はSORACOM FunnelへのUDP（`udp`）で、`mqtt` にするとSORACOM BeamのMQTTエントリポイントへpublishします（[SORACOM BeamでMQTT送信する](#soracom-beamでmqtt送信する)）。

```text
device container (cmd/device-sim)
  └─ TRANSPORT=udp:  UDP protobuf → funnel.soracom.io:23080
  └─ TRANSPORT=mqtt: MQTT 3.1.1 protobuf → beam.soracom.io:1883（トピック: bicycle/telemetry）
       └─ soratun container / SORACOM Arc
            └─ SORACOM Funnel（AWS IoTアダプタ） / SORACOM Beam（MQTTエントリポイント、MQTTSで転送）
                 └─ AWS IoT Core: bicycle/telemetry/<IMSI>
```

`device` は `soratun` コンテナのネットワーク名前空間を共有します。Arc用のインターフェースとルートはコンテナ内だけに作られ、PCのルーティングには影響しません。

### 前提条件

- Linux上でDocker EngineとDocker Composeが利用できること
- ホストのLinuxカーネルでTUN/TAPが利用できること
- ホストの `/dev/net/tun` をUID 65532から読み書きできること（[TUNデバイスの権限を確認する](#tunデバイスの権限を確認する)）
- SORACOM ArcのバーチャルSIM/Subscriberを作成済みであること
- バーチャルSIM/Subscriberが所属するグループで、SORACOM FunnelのAWS IoTアダプタが次のとおり設定されていること
  - 転送先URLのトピックの末尾が `#{imsi}`（例: `bicycle/telemetry/#{imsi}`）
  - コンテンツタイプが「バイナリ」で、「ペイロードのみ転送する」と「Send Payload as Binary」がON
  - 遅延計測で Funnel がデータを処理した時刻（t_f）を取る場合は、コンテンツタイプを「バイナリ」のまま「ペイロードのみ転送する」と「Send Payload as Binary」をOFFにする。メタデータ付きのJSONで届き、`websocket-server` はどちらの形式も配信できる（[internal/README.md](../internal/README.md) の「遅延計測のログ」を参照）
    - この設定は ECS へのデプロイとは関係なく切り替わり、JSON を読めない古いバージョンの `websocket-server` はメッセージを捨てて配信が止まる（`/healthz` では検出できず、捨てたメッセージは再送されない）。OFF にするのは、ECS のすべてのタスクが JSON に対応したバージョンに入れ替わったことを確かめてからにする
    - JSON に対応する前のバージョンへロールバックするときは、先に「ペイロードのみ転送する」と「Send Payload as Binary」を ON に戻してから行う

### SORACOM BeamでMQTT送信する

`TRANSPORT=mqtt` のとき、`device-sim` は `BEAM_MQTT_URL`（既定 `mqtt://beam.soracom.io:1883`）へMQTT 3.1.1で接続し、`MQTT_TOPIC`（既定 `bicycle/telemetry`）へQoS 0でpublishします。
ペイロードはUDPのときと同じ `telemetry.v1.Telemetry` のprotobufのバイト列です。デバイスからBeamまではTLSを使わず、BeamからAWS IoT CoreまでをBeamがMQTTSで接続します。
BeamはMQTT 5に対応していないため、`websocket-server` が使う `paho.golang`（MQTT 5専用）ではなく `paho.mqtt.golang` を使っています。

Beamと切断している間（再接続中を含む）のレコードは送らずに `publish failed: ... not connected to beam` をログに出して捨てます。古い位置情報を再送しても意味がないためです。
QoS 0なので、`published` のログが出てもAWS IoT Coreまで届いたとは限りません。送る直前に切れた場合は、Beamにも届かずに捨てられていることがあります。

#### AWS IoT Coreの準備

BeamはSORACOM FunnelのようにIAMロールを引き受けず、X.509のクライアント証明書でAWS IoT Coreに接続します。
TerraformのIoTモジュールはFunnel用のIAMロールしか作らないため、証明書とIoTポリシーはAWSコンソールなどで作成します。

1. AWS IoT Coreでモノ（Thing）と証明書を作成し、デバイス証明書・秘密鍵・Amazonルート CA 1を保存する
2. 証明書にIoTポリシーをアタッチする。トピックは `bicycle/telemetry/*` へのpublishだけを許可する

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": "iot:Connect",
      "Resource": "arn:aws:iot:<region>:<account>:client/device-sim"
    },
    {
      "Effect": "Allow",
      "Action": "iot:Publish",
      "Resource": "arn:aws:iot:<region>:<account>:topic/bicycle/telemetry/*"
    }
  ]
}
```

BeamがAWS IoT Coreへ接続するときのクライアントIDは、SORACOMのドキュメントに記載がありません。上の例はデバイスが送ったクライアントID（`MQTT_CLIENT_ID`）がそのまま使われる前提です。
接続が拒否される場合は、AWS IoT CoreのログでクライアントIDを確認し、`iot:Connect` のリソースを合わせてください。
AWS IoT Coreは同じクライアントIDの新しい接続で既存の接続を切断するため、複数の仮想デバイスを同時に動かすときは `MQTT_CLIENT_ID` を変えてください。

#### SIMグループの設定

バーチャルSIM/Subscriberが所属するグループで、SORACOM Beamの「MQTTエントリポイント」を次のとおり設定します（手順は[SORACOM公式のドキュメント](https://users.soracom.io/ja-jp/docs/beam/aws-iot-console/)を参照）。

- 認証情報ストアに、種別「X.509 証明書」で秘密鍵・デバイス証明書・CA証明書（Amazonルート CA 1）の内容を登録する
- 種別: Standard、プロトコル: MQTTS
- ホスト名: AWS IoT Coreのデータエンドポイント（Terraformの `module.iot.data_endpoint`。`xxxxxxxx-ats.iot.<region>.amazonaws.com`）、ポート番号: 8883
- クライアント証明書: ON、認証情報: 上で登録した証明書
- 「IMSI をトピックの末尾に追加」: ON（`bicycle/telemetry` が `bicycle/telemetry/<IMSI>` として転送され、`websocket-server` がトピックの末尾をIMSIとして読む）

FunnelとBeamの設定は同じグループに併存でき、どちらに届くかは `device-sim` の `TRANSPORT` で決まります。
`arc.json` の `arcAllowedIPs` は、`beam.soracom.io` の解決先のアドレスもカバーしている必要があります。

#### 起動と確認

`.env` で `TRANSPORT=mqtt` にして起動します。

```bash
docker compose up --build
```

正常に送信できると、`device` のログに接続と送信内容が表示されます。

```text
device-1  | ... mqtt connected to mqtt://beam.soracom.io:1883
device-1  | ... published seq=1 (45 bytes) sequence:1 timestamp_ms:... lat_e7:357494442 lon_e7:1398062215 ...
```

`mqtt connecting to ...` が繰り返される場合は、直後に出る `level=ERROR` のログ（MQTTクライアントが出す接続失敗の理由）を確認してください。
TCPの接続自体に失敗している場合はArcのセッションと `arcAllowedIPs` を、`CONNACK was not CONN_ACCEPTED` の場合はグループのBeamの設定とAWS IoT Coreのポリシーを確認してください。
接続できても `websocket-server` に届かない場合は、AWS IoT Coreの「MQTTテストクライアント」で `bicycle/telemetry/#` を購読し、BeamからAWS IoT Coreまで届いているか確かめてください。

#### 遅延計測との関係

BeamはFunnelのようなメタデータ付きのJSONを送らないため、`websocket-server` の `mqtt_received` に `funnel_timestamp_ms`（t_f）は出ません。
SORACOMからAWSまでの遅延をt₂ − t_fで分けて測ることはできず、デバイスの時刻を使ったt₂ − t₀（デバイスから `websocket-server` まで）になります。

#### 料金

Beamは、デバイスからBeamへのpublishとBeamから転送先へのpublishをそれぞれ1リクエストとして数えます。高頻度で送る場合はSORACOMの料金を確認してください。

### TUNデバイスの権限を確認する

`soratun` コンテナは非rootユーザー（UID 65532）で実行され、ホストの `/dev/net/tun` をそのままコンテナに渡して使います。コンテナ内のデバイスノードはホストのモードと所有者を引き継ぐため、ホスト側でUID 65532が読み書きできる必要があります。

```bash
ls -l /dev/net/tun
```

多くのディストリビューションでは、systemdの既定のudevルールにより `crw-rw-rw-`（`0666`）になっています。

`crw-------` など、UID 65532が読み書きできないモードになっている場合は、udevルールでモードを設定します。

```bash
echo 'KERNEL=="tun", MODE="0666"' | sudo tee /etc/udev/rules.d/99-tun.rules
sudo udevadm control --reload
sudo udevadm trigger --action=add --sysname-match=tun
sudo udevadm settle
ls -l /dev/net/tun
```

モードが変わらない場合はホストを再起動してください。`setfacl` などのACLだけで許可しても、コンテナ内のデバイスノードには反映されません。

> [!NOTE]
> この手順は、ホストを単一ユーザーで使う前提です。CVE-2026-99281が未修正のカーネルでは、`/dev/net/tun` を開けるローカルユーザーなら誰でも、所有者・グループが設定されていない永続TUN/TAPデバイスに接続できます。`soratun` のインターフェースはコンテナ内にあり、永続化もされないため影響を受けません。ほかのユーザーがいるホストで使う場合は、`uname -r` と `ip -d tuntap show` で状況を確認し、カーネルを更新してください。
>
> 上流カーネルの修正版は系列ごとに異なり、6.12系は6.12.117以降、6.18系は6.18.61以降、7.3系は7.3.2以降、7.4系は7.4-rc1以降はすべて修正済みです。それ以外の系列には上流の修正がありません。最新の修正状況は[CVE-2026-99281](https://www.cve.org/CVERecord?id=CVE-2026-99281)を参照してください。ディストリビューションのカーネルは独自のバージョン番号で修正を取り込むため、各ディストリビューションのセキュリティ情報でバックポートの有無を含む対応状況を確認してください。

初回セットアップの場合は、このまま[Arc設定ファイルを配置する](#arc設定ファイルを配置する)に進んでください。コンテナは[仮想デバイスを起動する](#仮想デバイスを起動する)で新しく作成されます。

すでにArcを設定してコンテナを作成済みの場合は、古い権限のデバイスノードが残っています。コンテナを再作成してください。

```bash
cd virtual_device
docker compose up -d --force-recreate
```

### Arc設定ファイルを配置する

SORACOMユーザーコンソールから取得した接続情報で `soratun/arc.json` を作成します。既存の設定がなければ、サンプルをコピーして各プレースホルダーを実際の値に置き換えます。

```bash
cd virtual_device
cp soratun/arc.json.sample soratun/arc.json
chmod 600 soratun/arc.json
```

`arc.json` がない状態で `docker compose up` を実行すると、`bind source path does not exist` というエラーで起動が止まります。その場合は上記の手順で `arc.json` を作成してください。

`arc.json` の `arcAllowedIPs` は、Funnelのエントリポイントが属する `100.127.0.0/16` をカバーしている必要があります。ユーザーコンソールが出力する設定では、この範囲が複数のCIDRに分割される場合があります。ユーザーコンソールが出力した値を優先し、秘密鍵を含む `arc.json` はGitにコミットしないでください。

### 仮想デバイスを起動する

必要に応じて環境変数を変更します。変更しない場合はComposeに記載されたデフォルト値で動作します。

```bash
cp .env.example .env
docker compose up --build
```

初回ビルド時に、CPUアーキテクチャに合った `soratun` v1.2.8を公式GitHub Releasesから取得し、SHA-256を検証してイメージにインストールします。PCへの `soratun` のインストールは不要です。

`device` はリポジトリのルートの `Dockerfile.dev` を使い、起動時にairで `cmd/device-sim` をビルドして実行します。`cmd/`・`internal/`・`gen/` の変更はホットリロードされます。ソースはビルドに必要なものだけをマウントし、`arc.json` はコンテナから見えません。

正常に送信できると、`device` のログにFunnelからの `200` 応答と送信内容が表示されます。

```text
device-1  | ... sent seq=1 response="200" (43 bytes) sequence:1 timestamp_ms:... lat_e7:357494442 lon_e7:1398062215 ...
```

Funnel側の設定によって応答内容は異なる場合があります。UDP応答がタイムアウトしても送信自体が失敗したとは限りませんが、継続して応答がない場合は、Arcのセッション、`arcAllowedIPs`、バーチャルSIM/Subscriberのグループ設定、Funnelのエラーログを確認してください。

次の応答が表示された場合、Arc接続とFunnelまでの通信は成功していますが、バーチャルSIM/Subscriberがグループに所属していません。

```text
400 No group ID is specified: ...
```

SORACOMユーザーコンソールの **SIM管理** で `arc.json` の `simId` に対応するバーチャルSIM/Subscriberを選び、**操作 → 所属グループを変更** から、Funnelを有効化したSIMグループへ所属させてください。詳しくは、SORACOM公式の[グループ切り替え手順](https://users.soracom.io/ja-jp/docs/group-configuration/set-group/)と[Funnelを有効化する手順](https://users.soracom.io/ja-jp/docs/funnel/enable-funnel/)を参照してください。

バックグラウンドで起動する場合と停止する場合は次のとおりです。

```bash
docker compose up --build -d
docker compose logs -f device
docker compose down
```

### 送信データ

[`internal/dummy/gpx/`](../internal/dummy/gpx/) にあるGPXファイルのうち、`GPX_FILE` で指定したもの（初期値は `dendai.gpx`）の周回コースを走るデータを、初期値では500ミリ秒ごとに送信します。GPXファイルはバイナリに埋め込むため、コースを増やすときは同じディレクトリに `.gpx` を置いてください。ペイロードはデバイス側リポジトリの `telemetry.v1.Telemetry` をprotobufでシリアライズしたバイト列で、デバイスの識別子は含みません。転送先のトピックの末尾に付くIMSIは、`arc.json` のバーチャルSIM/Subscriberで決まります。

| フィールド | 内容 |
|---|---|
| `sequence` | 送信ごとの通し番号（起動時に1から） |
| `timestamp_ms` | UNIX時刻 [ms] |
| `lat_e7` / `lon_e7` | 緯度・経度 [deg * 1e7] |
| `siv` | 捕捉衛星数（固定値 12） |
| `roll` / `pitch` | 姿勢角 [deg]（固定値） |
| `heading` | 走行中の区間の方位 [deg] |
| `speed` | 速度 [m/s] |

設定できる値は [`.env.example`](./.env.example) を参照してください。1秒間隔など高頻度でFunnelやBeamを利用する場合は、SORACOMの利用条件と料金も確認してください。

### ローカルでの確認

Compose設定の展開結果は次のコマンドで確認できます。

```bash
docker compose config
```

SORACOMを通さずにMQTTブローカまでの経路を試す場合は、リポジトリのルートの `compose.yaml`（`cmd/funnel-sim`）を使ってください。
