# Muse Integration Hub

English | [日本語](README.ja.md)

A Go MCP server that lets Muse delegate jobs to Claude and Codex on a home PC.

## Setup

Use Windows x64 with Go 1.26 or later and PowerShell 7. Build from the repository root.

```powershell
go build -o muse-hub.exe ./cmd/muse-hub
```

## First run

Generate a token and start the server in the same PowerShell session.

```powershell
$bytes = New-Object byte[] 32
[System.Security.Cryptography.RandomNumberGenerator]::Fill($bytes)
$env:MUSE_HUB_TOKEN = [Convert]::ToBase64String($bytes).TrimEnd('=').Replace('+', '-').Replace('/', '_')
.\muse-hub.exe
```

The server listens at `http://127.0.0.1:8787/mcp`. See the [usage guide](docs/usage.md) for Muse connectivity and authentication settings.

[MIT License](LICENSE)

## Nove image generation

With the jobs DB enabled and no delegation policy file, call authenticated MCP
`generate_image` with `prompt`. Optional fields are `negative_prompt`, `model`
(Nove engine ID), `lora` (style preset), `loras` (registered file/strength
pairs), `seed`, `width`, `height` and `steps`. Explicit LoRA entries replace
the same preset file before engine scaling. Nove accepts at most three distinct
files, with input strengths from 0.1 to 1.5. Omitted settings use Nove defaults.

Keep the immediate job ID and private artifact key. Poll `get_image_job` with
`job_id`; on success, pass its `artifact_id` and the original `artifact_key`
to `download_artifact`. The result records settings from the submitted graph.
Images run one at a time in submission order. After a restart, the hub checks
the saved Nove ID. If dispatch was interrupted before that ID was recorded,
the job remains running with a diagnostic and the queue waits for operator
reconciliation. Do not resubmit an unconfirmed generation.
