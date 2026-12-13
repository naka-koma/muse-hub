# Dot からの Hub 運用（隔離検証版）

接続済み Windows PC の通常セッションで、対象ビルドの `muse-hub.exe ops status`、`muse-hub.exe ops preview`、`muse-hub.exe ops request` を実行する。出力は queued / running と decision のみ。unknown は件数不明、busy は受付不可。request は更新成功時だけ終了コード 0。

Hub 所有者が対象ビルドに MUSE_HUB_LOCAL_OPS=1 を設定した場合のみ、127.0.0.1:18787 で専用の相互 TLS を受け付ける。Hub の %APPDATA%\MuseHubOps に hub.crt、hub.key、dot-ca.crt、Dot の同名ディレクトリに dot.crt、dot.key、hub-ca.crt を用意する。サーバー証明書の DNS 名は muse-hub-ops.localhost。専用 CA の署名鍵は両者に配らない。一般エージェントが Dot の秘密鍵を読める構成や、Dot が Hub の信頼設定を書き換えられる構成では有効化しない。

本番用の更新実行器は未実装。空でも executor_disabled になる。将来の単体更新には、本人が承認した固定版と旧版、承認ダイジェストを Dot が書き換えられない場所に置き、Hub の停止をまたいで受付停止を保持する正式な単体管理手段が必要。現在のテストでは一時 DB と専用 HTTP サービスの版切り替え・ヘルス・復旧を検証する。
