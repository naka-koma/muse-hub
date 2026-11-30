# Sessions and review

English | [日本語](review.ja.md)

## Review with real agents

On a Hub running without a disclosure policy, enable text delegation and choose conversation-capable agents from `list_models`. Call `discuss` with `mode: "agent_review"`. Only send input approved for both agents. Each role gets a separate conversation, including when both roles use the same provider.

```json
{"mode":"agent_review","generator":{"agent":"codex"},"reviewer":{"agent":"codex"},"task":"State the result of 2 + 3.","criteria":"The result must be 5.","artifact":"2 + 3 = 6","data_category":["code"],"rounds":2,"request_id":"critique-1"}
```

Omit `artifact` to generate a new draft. Supply one to start with a review. Each review checks any findings left from the previous round. `get_result` returns `workflow` with the latest artifact, steps, open findings, and reason. `approved` is the reviewer's judgment against the criteria. `round_limit` reports the findings still open at the limit. Invalid output or a worker error fails the workflow.

`list_jobs` identifies each child by its `parent_job_id`. Cancel the parent to stop the active child and end the review. The Hub allows one real review workflow at a time. The parent times out after four minutes, and each child uses the regular job timeout. The Hub buffers the workflow result in memory. Agent conversations follow the [saved conversation rules](jobs.md#continue-a-saved-conversation).

## Review with the dummy adapters

Start the Hub with a [disclosure policy](policy.md) that permits `read` and `consult` for `arithmetic` and allows `code: full` for both dummy adapters. The review runs entirely inside the Hub.

### Start a review

Call `discuss` with the following fixture. The proposer supplies a draft, the reviewer checks it, and the proposer applies the feedback. The Hub checks the receiving agent's policy before each handoff. One job can run one to three rounds.

```json
{"agents":["dummy_proposer","dummy_reviewer"],"topic":"2 + 3","context":"","data_category":["code"],"rounds":2,"mode":"review","request_id":"review-1"}
```

The response contains `job_id` and the Hub's `session_id`. Pass `job_id` to `get_result` to retrieve `review`, which contains the conclusion, agreements, differences, unresolved items, and round counts. The database stores the final summary and records intermediate decisions as audit metadata. Draft and feedback bodies are discarded. Current policy controls access to the stored summary.

### Continue a session

Call `list_sessions` to find recent sessions and check `resumable`. Repeat the fixture with a new `request_id` and the earlier `session_id` to continue it. The review receives the previously completed round count. Private adapter session IDs remain in the local database.

Loading a different policy revision seals older sessions. Restoring an earlier revision does not reopen them. A session marked as having used a temporary grant also requires a new session. Grants are disabled in the current implementation.

To verify a transfer refusal, change the reviewer override to `dummy_reviewer: {code: summary}` and restart the Hub. A new review now fails at the first full-draft transfer, and no review summary is returned.
