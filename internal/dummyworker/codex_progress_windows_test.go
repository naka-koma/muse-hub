package dummyworker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodexProgressOnlyExposesCompletedAgentMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.jsonl")
	events := codexThreadEvents{progress: path}
	for _, chunk := range []string{
		"{\"type\":\"thread.started\",\"thread_id\":\"fixture\"}\n",
		"{\"type\":\"item.completed\",\"item\":{\"type\":\"reasoning\",\"text\":\"private reasoning\"}}\n",
		"{\"type\":\"item.completed\",\"item\":{\"type\":\"command_execution\",\"text\":\"tool output\"}}\n",
		"{\"type\":\"item.updated\",\"item\":{\"type\":\"agent_message\",\"text\":\"incomplete\"}}\n",
		"{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",",
		"\"text\":\"user-facing message\"}}\n",
	} {
		if n, err := events.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "\"user-facing message\"\n" || events.thread != "fixture" {
		t.Fatalf("progress serialization = %q, thread = %q, error = %v", got, events.thread, err)
	}
}
