# Delegation and job results

English | [日本語](jobs.ja.md)

Use `delegate` to submit a job and `get_result` to retrieve its answer. Enable Claude or Codex to send jobs to those agents. The built-in dummy worker returns `5` for a test question.

## Start the Hub

Set `MUSE_HUB_TOKEN` as described in the [README](../README.md). In the same PowerShell session, set the path to a local SQLite file outside the repository and start the Hub.

```powershell
$jobDir = Join-Path $env:LOCALAPPDATA 'MuseHub'
New-Item -ItemType Directory -Path $jobDir -Force | Out-Null
$env:MUSE_HUB_JOBS_DB = Join-Path $jobDir 'muse-jobs.sqlite'
go run ./cmd/muse-hub
```

Leave `MUSE_HUB_CLAUDE_ASK_VOLUME` unset to use `delegate`. Follow the [Tailscale Serve instructions](usage.md#tailscale-serve) to connect from Muse.

## Let Muse choose an agent and model

1. Call `list_models` for all enabled agents, or pass `{"agent":"ollama"}` to filter the list. Use entries with `status: "available"`. For general prompts, choose an entry with `text_requests: true`. If the user requires local inference, choose an entry with `inference: "local"`. Claude and Codex report `"cloud"`.
2. Have Muse choose an agent for the task and pass its exact model ID as `model` in `delegate`. Each entry can mark the provider's default with `default: true`. Ollama also reports the Hub's configured default as `configured_model`. If `model` is omitted, the Hub uses the configured model or the provider default.
3. Pass the returned `job_id` to `get_result`. If a model was specified, the result includes the requested model ID.

For example, if Ollama lists `gemma4:12b` and accepts general prompts, Muse can send this request.

```json
{"agent":"ollama","model":"gemma4:12b","task":"What is 3 + 4? Reply with only the digit.","data_category":["code"],"request_id":"sample-local-1"}
```

An ID missing from the selected agent's list returns `model_not_available`. If the Hub cannot read that list, it returns `model_catalog_unavailable`. Use a new `request_id` when changing the agent or model.

## Continue a saved conversation

Use an agent that reports `conversations: true` in `list_models`. This requires text delegation and a Hub running without a disclosure policy. An agent's saved history cannot currently be checked under a disclosure policy.

Ask Muse to add a `conversation` object to `delegate` when you want to save the conversation. For example, to start a conversation for an outline:

```json
{"agent":"codex","task":"Help me outline a short article.","data_category":["code"],"request_id":"outline-1","conversation":{"action":"start","name":"Article outline"}}
```

- `start` returns a Hub `conversation_id` alongside the `job_id`. The first successful turn makes the conversation available for later calls. The display name is optional.
- `resume` takes the same agent and `"conversation":{"action":"resume","id":"<conversation_id>"}`. Omit `model` to reuse that agent's saved selection.
- `add_agent` takes a different supported agent and the same ID. Muse can include the reference text needed for the handoff in `context`. Each agent keeps its own history.

Omit `conversation` for a one-off job. The existing `session` field continues to control concurrency for those jobs. Only one turn can run at a time in a saved conversation. Send a new `request_id` for each turn. Wait for `get_result` before starting the next turn.

Call `list_conversations` to see recent IDs, display names, linked agents and last use. These associations survive Hub restarts and connector-token changes if the same job database and dedicated agent profile are available. The Hub keeps up to 100 turn answers in memory for `get_result`. Fetch an answer before restarting the Hub. The agent profile stores the conversation history.

If the Hub cannot confirm that a worker stopped, including after an abrupt shutdown during a turn, further turns for that conversation return `conversation_stop_unconfirmed`. Restarting the Hub preserves the block. You can detach the conversation and start a new one. Detaching leaves the agent's history in its profile.

The Hub uses a work directory beside the job database by default. To let Muse choose a registered directory on `start`, set `MUSE_HUB_CONVERSATION_WORKSPACES` to a JSON object mapping aliases to absolute paths, for example `{"drafts":"C:/path/to/drafts"}`. Pass `"workspace":"drafts"` inside the `conversation` object. Codex and native Claude can use registered directories. Docker Claude uses its isolated directory. A saved conversation reuses its original directory and the worker's existing restrictions apply in every turn.

`detach_conversation` takes a `conversation_id` and removes the Hub's links and any buffered turn answers for that conversation. The response identifies the detached agents and confirms that their profile histories remain.

## Export a three-line summary

Call `summarize_session` with the Hub conversation ID as `session_id`. If the conversation links multiple agents, pass `agent: "codex"` to select the Codex history. The tool currently reads text from completed Codex turns and uses a one-off job to summarize it. It requires Codex text delegation and a Hub running without a disclosure policy.

Use the returned `job_id` with `get_result`. A successful result contains the lines `結論：`, `決めたこと：` and `次の一手：`. The `summary_scope` identifies the session, agent, request time and number of completed turns. Submit any later conversation turn after the summary job has finished. The Hub buffers the validated summary in memory like a saved conversation answer. The caller handles writing it to any external ledger.

The Hub reports an error for unsupported agents, missing or empty history, more than 64 KiB of serialized messages, or invalid summary format.

## Approve a plan before producing text

Add `"approval_gate":{"operation":"produce_text"}` to `delegate` for Codex or the dummy arithmetic fixture. Codex presents a plan first. After the user approves, it produces the requested text in the same conversation and job. This mode uses the existing read-only worker. It requires a Hub running without a disclosure policy.

Wait for `awaiting_approval` and show the `approval.plan` returned by `get_result`. Call `resolve_approval` with the `job_id`, the matching `approval_id`, and the user's `decision` of `approve` or `reject`. An optional `comment` records the user's decision without editing the plan. `list_jobs` shows the pending approval ID. An exact repeat of the decision is safe.

Rejection or cancellation ends the job. A pending approval expires after five minutes. Hub restart ends pending jobs as `interrupted`; submit a fresh job to request approval again.

## Attach and retrieve files

On a Hub running without a disclosure policy, generate a random 32-byte key and encode it as unpadded base64url. Reuse it as `artifact_key` for this work. The key controls access to files and attachment job results. To use attachments in a saved conversation, provide the key when starting that conversation. Use the same key for later turns and summaries.

1. Call `upload_artifact` with `artifact_key`, a fresh `request_id`, `name`, `mime_type`, `size`, `sha256`, and the first chunk as `data_b64` (standard base64). For subsequent chunks, send the key, `artifact_id`, `offset` from `next_offset`, and `data_b64`. Use 64 KiB chunks, with a shorter last chunk as needed. Wait for `complete`.
2. In `delegate`, specify `agent: "codex"`, the key, `input_artifacts: ["<artifact_id>"]`, and optionally `output_artifacts: [{"name":"answer.txt"}]`. The Hub stages UTF-8 text and supplies it to Codex as reference data. The current adapter accepts up to five inputs and five named outputs, with a 64 KiB serialized input budget. Other agents and combined approval-gate attachments return an explicit error.
3. Pass the `job_id` and key to `get_result`. On success, `artifacts` lists requested outputs with sizes and SHA-256 digests. Call `download_artifact` with each ID and the key, advancing `offset` using the returned `next_offset` until complete. Check the digest after assembling the chunks.

Files have a 10 MiB transport limit, and the Hub reserves at most 128 MiB across 512 artifacts, including incomplete uploads. Artifacts expire after seven days. Output from a failed or cancelled job is discarded. Uploads, downloads and result access are scoped to the key, and the Hub uses internal filenames for staging.

Codex accepts `text/*`, `application/json`, and `application/xml` with valid UTF-8 contents. It returns files as `text/plain` within its normal response size limit. Expiry deletes the Hub's artifact copy. Text sent to an agent may remain in that agent's saved conversation. If you roll back to a Hub release without artifact support, restore a database backup from before enabling artifacts so that the older server cannot expose key-protected results.

## Poll job progress

Use `get_progress` with a `job_id` to poll a running or completed job. Pass the returned `next_cursor` as `cursor` on the next call. Each event has a sequence number, timestamp, type and text. Set `limit` from 1 to 64. `has_more` means you can fetch another page immediately.

All jobs report state transitions. Codex can also report user-facing messages before completion (`output_mode: "agent_messages"`). Other agents report `"status_only"`. Messages are provisional. Use `get_result` for the final result.

The Hub buffers up to 64 output messages per job and 1,024 across jobs, at most 2,048 bytes per message. `truncated` signals that some events after your cursor are unavailable. Buffered messages are held in memory for up to seven days. After restart, job states and cursors remain available.

## Check delegation with a dummy job

Call `delegate` with these arguments. Generate a new opaque `request_id` for each new job and reuse it only when retrying the same request. The optional `session` limits that session to one active job.

```json
{"agent":"dummy","task":"2 + 3","context":"","data_category":["code"],"request_id":"sample-1","session":"demo"}
```

`delegate` returns a `job_id` immediately. On a later turn, pass it to `get_result`. A completed job has `status: "succeeded"` and `result: "5"`. `cancel_job` takes the same ID and reports cancellation once the worker has stopped. `list_jobs` returns the 100 most recent summaries without result text.

- At most five jobs can be active at a time. An overlapping request in the same session returns `session_busy`. Reusing a request ID for a different request returns `request_id_conflict`.
- A job times out after 30 seconds. Queued or running jobs found on startup are marked `interrupted`. Submit a new request ID to run the same fixture again.
- SQLite stores job IDs, timestamps, status, results, agent names, requested model IDs, and hashes used to detect retries. The original request ID, session ID, and input text are not stored. Finished jobs and their retry records are removed after seven days during normal access or startup.

## Verify child process cancellation on Windows

Set `MUSE_HUB_DUMMY_SUBPROCESS=1` before starting the Hub with the job database. This uses the same fixture and runs for about five seconds. The Hub starts a fixed helper and its child inside a Windows Job Object. No tool argument is used as a command, and the helper does not inherit the Hub token.

Submit the fixture with a fresh `request_id` and call `cancel_job` with the returned ID while it is running. `cancelled` means that the helper waited for its child and the Hub confirmed that the process tree stopped. If the Hub cannot confirm the stop, the job reports `failed`. Turning off this setting restores the in-process worker.

## Check Codex delegation on Windows

Create a dedicated Codex home outside the repository and sign in to Codex there. Use `codex login` with `CODEX_HOME` set to that directory in a separate PowerShell session. Set `MUSE_HUB_CODEX_HOME` to the same directory and `MUSE_HUB_CODEX_EXE` to the absolute path to the native `codex.exe` before starting the Hub with the job database.

Call `delegate` with `agent: "codex"`, `task: "2 + 3"`, empty `context`, `data_category: ["code"]`, and a fresh `request_id`. Use the returned ID with `get_result` and expect `succeeded` with result `"5"`. The Hub sends a fixed arithmetic prompt, runs Codex with tools such as shell and web search disabled, and accepts only the expected answer. When using a policy, allow the `code` category and `arithmetic` resource for Codex.

### Send text and context to Codex

With Codex configured, set `MUSE_HUB_CODEX_TEXT=1` before starting a Hub with no disclosure policy. Submit a nonempty `task` of up to 4 KiB and optional reference `context` of up to 16 KiB, measured in UTF-8 bytes. Keep `data_category: ["code"]` and use a fresh `request_id` when either field changes.

```json
{"agent":"codex","task":"Summarize the context in one sentence.","context":"The sample build took 2 minutes. The previous build took 5 minutes.","data_category":["code"],"request_id":"summary-1"}
```

Submit only text you can share with Codex. The CLI gets the text over standard input and uses the same restricted tool setup as the arithmetic check. The Hub saves the reply for `get_result`, with a limit of 16 KiB. A Hub with a disclosure policy accepts only the fixed probe and withholds results from earlier free-text requests.

## Delegate to Claude

Set `MUSE_HUB_JOBS_DB` and choose how to run Claude. You can omit `MUSE_HUB_CLAUDE_BACKEND` when you configure only one backend.

### Run Claude in Docker

Prepare the [isolated Claude container](claude-isolation.md) and keep its Compose proxy running. To launch the Hub, set `MUSE_HUB_CLAUDE_BACKEND=docker` and set `MUSE_HUB_CLAUDE_AUTH_VOLUME` to the dedicated login volume.

### Run the Windows CLI with a dedicated profile

Use a Claude Code release that supports `--restricted` and `--safe-mode`. In a separate PowerShell session, create a dedicated directory and sign in.

```powershell
$claudeProfile = Join-Path $env:LOCALAPPDATA 'MuseHub\claude-profile'
New-Item -ItemType Directory -Path $claudeProfile -Force | Out-Null
$env:CLAUDE_CONFIG_DIR = $claudeProfile
claude auth login --claudeai
```

Set these variables in the PowerShell session that starts the Hub.

```powershell
$env:MUSE_HUB_CLAUDE_BACKEND = 'native'
$env:MUSE_HUB_CLAUDE_EXE = (Get-Command claude.exe).Source
$env:MUSE_HUB_CLAUDE_CONFIG_DIR = Join-Path $env:LOCALAPPDATA 'MuseHub\claude-profile'
```

The CLI runs with the Windows user's permissions. Choose Docker if you need a separate filesystem and restricted network routing.

### Submit a Claude job

Use `agent: "claude"` with `delegate`, then pass its job ID to `get_result`. Both backends send prompts over standard input and disable tools and connectors. Set `MUSE_HUB_CLAUDE_TEXT=1` to allow tasks and context when the Hub has no disclosure policy. Claude uses the same input and output limits as Codex and runs one job at a time.

## Delegate to Ollama

Start Ollama on the same PC and use `ollama list` to choose an installed text model. Set `MUSE_HUB_OLLAMA_MODEL` to that model and configure the job database. The Hub uses Ollama's local-only model reference and accepts loopback API addresses. It checks that the model supports text generation before it starts.

Use `agent: "ollama"` with `delegate` and pass the job ID to `get_result`. Set `MUSE_HUB_OLLAMA_TEXT=1` to allow tasks and context when the Hub has no disclosure policy. When a running request is cancelled, the Hub closes the Ollama connection. It records `failed` if Ollama does not confirm that generation stopped.
