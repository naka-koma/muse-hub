package asyncjobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestArtifactTransferChecksHashOwnerAndExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.sqlite")
	m := openTestManager(t, path, time.Second)
	ctx := t.Context()
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	owner, _ := ArtifactOwner(key)
	other, _ := ArtifactOwner(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)))
	data := append(bytes.Repeat([]byte("a"), ArtifactChunkBytes), []byte("end")...)
	sum := sha256.Sum256(data)
	initial := ArtifactUpload{Name: "draft.txt", MIME: "text/plain", Size: len(data), SHA256: hex.EncodeToString(sum[:]), Key: key, RequestID: "upload", Data: base64.StdEncoding.EncodeToString(data[:ArtifactChunkBytes])}
	for _, name := range []string{"../draft.txt", "folder/draft.txt", "C:\\draft.txt", "."} {
		bad := initial
		bad.Name = name
		if _, err := m.UploadArtifact(ctx, bad); !errors.Is(err, ErrArtifactInvalid) {
			t.Fatalf("unsafe name accepted: %q: %v", name, err)
		}
	}
	oversize := initial
	oversize.Size = MaxArtifactBytes + 1
	if _, err := m.UploadArtifact(ctx, oversize); !errors.Is(err, ErrArtifactInvalid) {
		t.Fatalf("oversize = %v", err)
	}
	state, err := m.UploadArtifact(ctx, initial)
	if err != nil || state.Complete || state.NextOffset != ArtifactChunkBytes {
		t.Fatalf("initial = %+v, %v", state, err)
	}
	if duplicate, err := m.UploadArtifact(ctx, initial); err != nil || duplicate != state {
		t.Fatalf("retry = %+v, %v", duplicate, err)
	}
	if _, err := m.DownloadArtifact(ctx, owner, state.ID, 0); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("incomplete download = %v", err)
	}
	final := ArtifactUpload{ID: state.ID, Key: key, Offset: state.NextOffset, Data: base64.StdEncoding.EncodeToString([]byte("bad"))}
	if _, err := m.UploadArtifact(ctx, final); !errors.Is(err, ErrArtifactChecksum) {
		t.Fatalf("bad checksum = %v", err)
	}
	final.Data = base64.StdEncoding.EncodeToString([]byte("end"))
	if result, err := m.UploadArtifact(ctx, final); err != nil || !result.Complete {
		t.Fatalf("final = %+v, %v", result, err)
	}
	if _, err := m.DownloadArtifact(ctx, other, state.ID, 0); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("wrong owner = %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openTestManager(t, path, time.Second)
	one, err := m.DownloadArtifact(ctx, owner, state.ID, 0)
	if err != nil || one.Complete || one.NextOffset != ArtifactChunkBytes {
		t.Fatalf("first download = %+v, %v", one.Artifact, err)
	}
	two, err := m.DownloadArtifact(ctx, owner, state.ID, one.NextOffset)
	if err != nil || !two.Complete || two.Data != final.Data {
		t.Fatalf("second download = %+v, %v", two, err)
	}
	m.now = func() time.Time { return state.ExpiresAt.Add(time.Second) }
	if _, err := m.DownloadArtifact(ctx, owner, state.ID, 0); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("expired artifact = %v", err)
	}
}

func TestFailedJobDiscardsArtifacts(t *testing.T) {
	m := openTestManager(t, filepath.Join(t.TempDir(), "jobs.sqlite"), time.Second)
	owner, _ := ArtifactOwner(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	id := submit(t, m, Submission{RequestID: "job", WorkKey: "job", Agent: "codex", ArtifactOwner: owner,
		Run: func(ctx context.Context) (string, error) {
			if err := SaveJobArtifacts(ctx, []ArtifactOutput{{Name: "output.txt", MIME: "text/plain", Data: []byte("uncommitted")}}); err != nil {
				return "", err
			}
			return "", ErrArtifactOutputInvalid
		}})
	if got := awaitStatus(t, m, id, Failed).FailureCode; got != ErrArtifactOutputInvalid.Error() {
		t.Fatalf("failure code = %q", got)
	}
	var count int
	if err := m.store.conn.QueryRowContext(t.Context(), `SELECT count(*) FROM artifacts WHERE job_id=?`, id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("retained failed output = %d, %v", count, err)
	}
}

func TestArtifactKeyCannotClaimExistingConversation(t *testing.T) {
	m := openTestManager(t, filepath.Join(t.TempDir(), "jobs.sqlite"), time.Second)
	start := ConversationSubmission{
		ConversationRequest: ConversationRequest{Action: "start"},
		Agent:               "codex", Model: "fixture-model", Backend: "fixture", RequestID: "start", WorkKey: "start",
		Run: func(_ context.Context, _ ConversationTurn) (ConversationAnswer, error) {
			return ConversationAnswer{ThreadID: "fixture-thread", Text: "fixture"}, nil
		},
	}
	first, err := m.SubmitConversation(t.Context(), start)
	if err != nil {
		t.Fatal(err)
	}
	awaitStatus(t, m, first.JobID, Succeeded)
	resume := start
	resume.Action, resume.ID = "resume", first.ConversationID
	resume.RequestID, resume.WorkKey = "protected-resume", "protected-resume"
	resume.ArtifactOwner, err = ArtifactOwner(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SubmitConversation(t.Context(), resume); !errors.Is(err, ErrArtifactConversationKey) {
		t.Fatalf("claim attempt = %v", err)
	}
	resume.ArtifactOwner = ""
	resume.RequestID, resume.WorkKey = "ordinary-resume", "ordinary-resume"
	second, err := m.SubmitConversation(t.Context(), resume)
	if err != nil {
		t.Fatal(err)
	}
	awaitStatus(t, m, second.JobID, Succeeded)
}
