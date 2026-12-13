# Muse連携ハブ

[English](README.md) | 日本語

Museから自宅PCのClaudeやCodexに依頼を送るための、Go製MCPサーバーです。

## セットアップ

Windows x64で、Go 1.26以降とPowerShell 7を使います。リポジトリのルートでビルドします。

```powershell
go build -o muse-hub.exe ./cmd/muse-hub
```

## 初回実行

同じPowerShellでトークンを生成して起動します。

```powershell
$bytes = New-Object byte[] 32
[System.Security.Cryptography.RandomNumberGenerator]::Fill($bytes)
$env:MUSE_HUB_TOKEN = [Convert]::ToBase64String($bytes).TrimEnd('=').Replace('+', '-').Replace('/', '_')
.\muse-hub.exe
```

起動後は `http://127.0.0.1:8787/mcp` に接続できます。Museから接続する手順や認証の設定は[利用ガイド](docs/usage.ja.md)を参照してください。

[MITライセンス](LICENSE)

## Noveでの画像生成

ジョブDBを有効にして委任ポリシーファイルを設定していないハブでは、認証付きMCPの
`generate_image` に `prompt` を渡すと、ジョブIDと成果物取得キーがすぐに返ります。
`model` はNoveのエンジンID、`lora` はスタイルプリセット名です。
`loras` には登録済みのファイル名と重みを指定します（例：
`[{"file":"flat.safetensors","strength":0.45}]`）。同じLoRAを両方で指定すると個別指定を優先し、
その後にエンジンの倍率を適用します。統合後は最大3件、入力重みは0.1〜1.5です。

`get_image_job` にジョブIDを渡すと、状態、生成グラフの実績値、成功時の成果物IDが返ります。
PNGはその成果物IDと受付時のキーを使って `download_artifact` で取得できます。
ハブ再起動時は保存済みのNove受付IDで照合します。送信の成否が不明なときは、
手動照合まで当該ジョブと後続の生成を保留します。
