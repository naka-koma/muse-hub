# ジョブの委譲と結果取得

[English](jobs.md) | 日本語

`delegate` で依頼を送り、`get_result` で回答を受け取ります。ClaudeやCodexを設定すると委譲先に選べます。疎通の確認には、固定の質問に `5` を返すダミーワーカーを使えます。

## Hubの起動

[README](../README.ja.md) の手順で `MUSE_HUB_TOKEN` を設定します。同じPowerShellで、リポジトリ外にSQLiteファイルの保存先を指定し、Hubを起動してください。

```powershell
$jobDir = Join-Path $env:LOCALAPPDATA 'MuseHub'
New-Item -ItemType Directory -Path $jobDir -Force | Out-Null
$env:MUSE_HUB_JOBS_DB = Join-Path $jobDir 'muse-jobs.sqlite'
go run ./cmd/muse-hub
```

`delegate` を使うときは `MUSE_HUB_CLAUDE_ASK_VOLUME` を未設定にします。Museからは [Tailscale Serveの手順](usage.ja.md#tailscale-serve) で接続します。

## Museでエージェントとモデルを選ぶ

1. Museから `list_models` を呼び、`status: "available"` のエージェントを確認します。`{"agent":"ollama"}` のように指定すると、対象を絞れます。自由入力には `text_requests: true`、ローカル推論の指定がある場合には `inference: "local"` のエージェントを選びます。ClaudeとCodexは `"cloud"` を返します。
2. Museが依頼に合う `agent` とモデルIDを選び、`delegate` に `agent` と `model` として渡します。提供元の既定モデルには `default: true` が付きます。OllamaはHubで設定した既定モデルも `configured_model` で返します。`model` を省略すると、Hubで設定したモデルか提供元の既定モデルを使います。
3. 返された `job_id` を `get_result` に渡します。モデルを指定した場合は、指定したモデルIDも結果に含まれます。

たとえば、Ollamaが自由入力に対応し、一覧に `gemma4:12b` があれば、Museは次の引数で依頼できます。

```json
{"agent":"ollama","model":"gemma4:12b","task":"What is 3 + 4? Reply with only the digit.","data_category":["code"],"request_id":"sample-local-1"}
```

選んだエージェントの一覧にないモデルを指定すると `model_not_available`、Hubが一覧を取得できない場合は `model_catalog_unavailable` が返ります。エージェントやモデルを変える場合は、新しい `request_id` を使います。

## 保存した会話を続ける

`list_models` で `conversations: true` が返るエージェントを使います。自由入力を有効にし、開示ポリシーを読み込んでいないHubで利用できます。現在は、エージェントが保存した履歴をポリシーで判定できないためです。

会話を保存したい場合は、Museから `delegate` に `conversation` を渡します。記事の構成を相談する場合は、たとえば次のように始めます。

```json
{"agent":"codex","task":"記事の構成を一緒に考えてください。","data_category":["code"],"request_id":"outline-1","conversation":{"action":"start","name":"記事の構成"}}
```

- `start` は `job_id` とHubの `conversation_id` を返します。最初のターンが成功すると、その会話を再開できるようになります。表示名は任意です。
- `resume` には同じエージェントと `"conversation":{"action":"resume","id":"<conversation_id>"}` を渡します。`model` を省略すると、そのエージェントで前回使ったモデルを引き継ぎます。
- `add_agent` には別の対応エージェントと同じ会話IDを渡します。Museは引き継ぎに必要な情報を `context` に添えられます。各エージェントは自分の会話履歴を保持します。

単発の依頼は `conversation` を省略します。従来の `session` は単発ジョブの同時実行制限に引き続き使えます。保存した会話では、一度に1ターンだけ実行できます。ターンごとに新しい `request_id` を使い、`get_result` で結果を確認してから次の依頼を送ります。

`list_conversations` で、最近使った会話のID、表示名、紐づけたエージェント、最終利用時刻を確認できます。同じジョブDBとエージェントの専用プロファイルを使えば、Hubの再起動や接続トークンの変更後も会話を続けられます。Hubは `get_result` で取得できる回答を最大100件、メモリに保持します。回答はHubを再起動する前に取得してください。会話履歴はエージェントのプロファイルに残ります。

ワーカーの停止を確認できない場合や、ターンの途中でHubが異常終了した場合、その会話への次の依頼は `conversation_stop_unconfirmed` で拒否されます。この制限は再起動後も続きます。別の会話を始めることや、元の会話の紐づけを解除することはできます。解除してもエージェント側の履歴は残ります。

作業場所を指定しない場合、HubはジョブDBと同じ場所に作業ディレクトリを作ります。Museに登録済みの作業場所を選ばせるには、`MUSE_HUB_CONVERSATION_WORKSPACES` に `{"drafts":"C:/path/to/drafts"}` のような名前と絶対パスの対応を設定します。`start` 時に `conversation` の中で `"workspace":"drafts"` と指定します。この指定はCodexとWindows版Claudeで使えます。Docker版Claudeは隔離環境の作業場所を使います。再開時も同じ作業場所と実行制限を使います。

`detach_conversation` に `conversation_id` を渡すと、Hub上の紐づけとメモリにある回答を削除します。結果には紐づけを解除したエージェントと、そのプロファイルに履歴が残ることが含まれます。

## 会話の要約を3行で書き出す

`summarize_session` の `session_id` にHubの会話IDを渡します。複数のエージェントを紐づけた会話では、`agent: "codex"` を指定するとCodexの履歴を要約できます。開示ポリシーを読み込まず、Codexの自由入力を有効にしたHubで使えます。

返された `job_id` を `get_result` に渡すと、「結論」「決めたこと」「次の一手」の3行が `result` に入ります。`summary_scope` で対象の会話、エージェント、依頼時刻、完了済みターン数を確認できます。要約は元の会話とは別のジョブで実行します。次のターンは要約ジョブが完了してから送ってください。確認した要約はHubのメモリに保持し、台帳への記入は呼び出し側で行います。

対応外のエージェント、取得できない履歴、空の履歴、シリアライズ後に64 KiBを超えた履歴、形式に合わない要約はエラーになります。

## 文章を作る前に計画を承認する

Codexまたはダミーの計算問題で、`delegate` に `"approval_gate":{"operation":"produce_text"}` を追加します。Codexはまず計画を提示します。利用者が承認したあと、同じ会話とジョブで依頼された文章を作ります。この機能は、開示ポリシーを読み込んでいないHubで既存の読み取り専用ワーカーを使います。

`get_result` が `awaiting_approval` になったら、`approval.plan` を利用者に提示します。`resolve_approval` に `job_id`、該当する `approval_id`、利用者が選んだ `approve` または `reject` を渡します。任意の `comment` で判断について補足できます。`list_jobs` でも承認待ちのIDを確認できます。同じ判断を再送しても再実行は始まりません。

却下やキャンセルでジョブは終了します。承認待ちの有効期限は5分です。Hubの再起動時は `interrupted` で終了するため、再度承認を求めるときは新しいジョブを作ります。

## ファイルを添付して成果物を受け取る

開示ポリシーを読み込んでいないHubで使えます。ランダムな32バイトをパディングなしのbase64urlでエンコードし、`artifact_key` として使います。ファイルと添付ジョブの結果を取得するときに同じキーが必要です。保存する会話で添付を使う場合は、会話の開始時にキーを指定し、以降の依頼や要約にも同じキーを渡します。

1. `upload_artifact` にキー、新しい `request_id`、`name`、`mime_type`、`size`、`sha256` と、標準Base64でエンコードした先頭の `data_b64` を送ります。続きはキーと `artifact_id`、前回の `next_offset` を `offset` に指定し、次の `data_b64` を送ります。1回64 KiBずつ送り、最後だけ残りの長さにします。`complete` で完了を確認します。
2. `delegate` に `agent: "codex"`、キーと `input_artifacts: ["<artifact_id>"]` を渡します。出力ファイルが必要なら `output_artifacts: [{"name":"answer.txt"}]` を指定します。HubはUTF-8の本文を一時領域に配置し、Codexに参考資料として渡します。初期実装では入力と出力は各5件、モデルに渡す入力はJSON化した時点で64 KiBまでです。他のエージェントや承認ゲートとの添付の併用はエラーになります。
3. `get_result` に `job_id` とキーを渡します。成功時は `artifacts` に出力ID、サイズ、SHA-256が返ります。`download_artifact` にIDとキーを渡し、`next_offset` を次の `offset` として完了まで取得します。連結したデータのSHA-256を照合してください。

アップロードは1ファイル10 MiBまでです。Hub全体では未完了の分も含め512件、128 MiBまで確保します。保存期間は7日間です。失敗またはキャンセルしたジョブの出力は削除します。準備用のファイル名にはHubが内部で発行した名前を使います。

Codexに渡せるMIME型は `text/*`、`application/json`、`application/xml` で、本文はUTF-8が必要です。出力はCodexの通常の応答サイズ上限に収まる `text/plain` です。期限が来るとHub上のファイルは削除されます。エージェントに渡した本文は会話履歴に残ることがあります。添付機能を持たない旧版へ戻すときは、キーで保護された結果を旧版が公開しないよう、この機能を有効にする前のデータベースをバックアップから復元してください。

## ジョブの進捗を確認する

`get_progress` に `job_id` を渡すと、実行中や完了済みのジョブの進捗を取得できます。次の呼び出しでは、返された `next_cursor` を `cursor` に渡します。各イベントには連番、時刻、種類、本文が含まれます。`limit` は1〜64件です。`has_more` が真なら、続きのページをすぐに取得できます。

すべてのジョブで状態の変化を確認できます。Codexでは、完了前に利用者向けのメッセージも返る場合があります（`output_mode: "agent_messages"`）。他のエージェントは状態のみを返します（`"status_only"`）。確定した回答は `get_result` で取得します。

Hubは1ジョブにつき64件、全体で1,024件までメッセージを保持します。1件あたりの上限は2,048バイトです。`truncated` は、指定したカーソル以降に欠落したイベントがあることを示します。メッセージは最大7日間メモリに保持します。再起動後もジョブの状態とカーソルは使えます。

## ダミージョブで委譲を確認する

次の引数で `delegate` を呼びます。新しいジョブごとに別の `request_id` を作り、同じ依頼を再送するときだけ再利用してください。`session` は任意です。同じセッションで実行できるジョブは1件です。

```json
{"agent":"dummy","task":"2 + 3","context":"","data_category":["code"],"request_id":"sample-1","session":"demo"}
```

`delegate` はすぐに `job_id` を返します。次のターンでそのIDを `get_result` に渡してください。完了すると `status: "succeeded"` と `result: "5"` が返ります。中断する場合は、同じIDを `cancel_job` に渡します。ワーカーの停止を確認してから状態を返します。`list_jobs` では結果本文を除いた直近100件を確認できます。

- 同時に実行できるジョブは最大5件です。同じセッションで別の依頼が実行中なら `session_busy`、同じ `request_id` を別の依頼に使った場合は `request_id_conflict` が返ります。
- タイムアウトは30秒です。起動時に待機中または実行中のジョブが残っていれば `interrupted` にします。同じサンプルをもう一度実行するには、新しい `request_id` を指定してください。
- SQLiteにはジョブID、時刻、状態、結果、エージェント名、指定したモデルID、再送判定用のハッシュを保存します。依頼IDとセッションIDの元の文字列や、入力本文は保存しません。完了から7日経過したジョブと再送記録は、次の起動時またはアクセス時に削除します。

## Windowsで子プロセスの停止を確認する

ジョブDBを指定したうえで、Hubの起動前に `MUSE_HUB_DUMMY_SUBPROCESS=1` を設定します。同じダミー処理を約5秒かけて実行します。Hubは固定の補助プロセスとその子をWindowsのJob Objectにまとめます。ツールの引数をコマンドとして実行せず、Hubのトークンも補助プロセスに渡しません。

新しい `request_id` でダミージョブを開始し、実行中に返されたIDを `cancel_job` に渡してください。補助プロセスが子の終了を待ち、Hubが親子の停止を確認できた場合に `cancelled` を返します。停止を確認できなかった場合は `failed` になります。設定を外して起動すると、Hub内でダミー処理を実行します。

## WindowsでCodexへの委譲を確認する

リポジトリの外にCodex専用ディレクトリを作ります。別のPowerShellで `CODEX_HOME` にそのディレクトリを指定し、`codex login` でログインします。Hubを起動するときは `MUSE_HUB_CODEX_HOME` に同じディレクトリを指定します。`MUSE_HUB_CODEX_EXE` にはWindows版 `codex.exe` の絶対パスを指定します。ジョブDBも設定してください。

ダミージョブの例の `agent` を `"codex"` に変更します。新しい `request_id` を指定し、`delegate` を呼びます。返ったIDを `get_result` に渡すと、完了時に `succeeded` と結果 `"5"` が返ります。Hubは固定の計算問題を送り、シェルやWeb検索などを無効にします。回答は `"5"` だけを受け付けます。ポリシーを使う場合は、Codexに `code` カテゴリと `arithmetic` リソースを許可します。

### 文章や文脈をCodexに送る

Codexの設定を済ませ、ポリシーを読み込まないHubの起動時に `MUSE_HUB_CODEX_TEXT=1` を設定します。`task` は必須で最大4 KiB、参照用の `context` は任意で最大16 KiBです。上限はUTF-8のバイト数で数えます。`data_category: ["code"]` を指定し、依頼や文脈を変えたら新しい `request_id` を使います。

```json
{"agent":"codex","task":"contextを1文で要約して","context":"今回のビルドは2分で終わった。前回は5分かかった。","data_category":["code"],"request_id":"summary-1"}
```

Codexに共有できる文章を指定してください。CLIには標準入力で文章を渡し、計算問題と同じツール制限を使います。Hubは最大16 KiBの回答を保存し、`get_result` で返します。ポリシーを読み込んだHubでは固定の計算問題だけを受け付け、過去の自由入力への回答の取得も拒否します。

## Claudeに委譲する

`MUSE_HUB_JOBS_DB` を設定し、Claudeの起動方式を選びます。片方だけを設定する場合、`MUSE_HUB_CLAUDE_BACKEND` は省略できます。

### Dockerで起動する

[Claude用の隔離コンテナ](claude-isolation.ja.md) を準備し、Composeのプロキシを起動します。Hubの起動時は `MUSE_HUB_CLAUDE_BACKEND=docker` を指定します。`MUSE_HUB_CLAUDE_AUTH_VOLUME` には専用ボリュームの名前を設定します。

### Windows版CLIを専用プロファイルで起動する

`--restricted` と `--safe-mode` を使えるClaude Codeを用意します。別のPowerShellで専用ディレクトリを作り、Claudeにログインします。

```powershell
$claudeProfile = Join-Path $env:LOCALAPPDATA 'MuseHub\claude-profile'
New-Item -ItemType Directory -Path $claudeProfile -Force | Out-Null
$env:CLAUDE_CONFIG_DIR = $claudeProfile
claude auth login --claudeai
```

Hubを起動するPowerShellで次の設定を追加します。

```powershell
$env:MUSE_HUB_CLAUDE_BACKEND = 'native'
$env:MUSE_HUB_CLAUDE_EXE = (Get-Command claude.exe).Source
$env:MUSE_HUB_CLAUDE_CONFIG_DIR = Join-Path $env:LOCALAPPDATA 'MuseHub\claude-profile'
```

CLIはWindowsのユーザー権限で動きます。ファイルシステムや通信経路を分離したい場合はDockerを選びます。

### Claudeにジョブを送る

`delegate` に `agent: "claude"` を指定し、返ったジョブIDで `get_result` を呼びます。どちらの方式も、質問は標準入力で渡し、ツールとコネクタを無効にします。ポリシーを読み込まないHubで `MUSE_HUB_CLAUDE_TEXT=1` を設定すると、文章や文脈も送れます。入力と回答の上限はCodexと同じです。Claudeは一度に1件のジョブを実行します。

## Ollamaに委譲する

同じPCでOllamaを起動し、`ollama list` でインストール済みのモデルから選びます。`MUSE_HUB_OLLAMA_MODEL` にモデル名を設定し、ジョブDBも指定します。HubはOllamaにローカル推論を指定します。接続先として受け付けるのはループバックIPだけです。Hubの起動時に、モデルが文章を生成できることを確認します。

`delegate` に `agent: "ollama"` を指定し、返ったジョブIDで `get_result` を呼びます。ポリシーを読み込まないHubで `MUSE_HUB_OLLAMA_TEXT=1` を設定すると、文章や文脈も送れます。実行中のジョブをキャンセルすると、HubはOllamaとの接続を閉じます。生成の停止を確認できない場合、状態は `failed` になります。
