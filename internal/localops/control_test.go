package localops

import (
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

// The adapter owns exactly one disposable HTTP service. The pinned approval
// is independent of the candidate and never comes from the request.
type fixture struct {
	candidate string
	approved  bool
	old       string
	live      string
	server    *httptest.Server
	switches  int
}

func (f *fixture) start(version string) {
	if f.server != nil {
		f.server.Close()
	}
	f.live = version
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" || version == "broken" {
			http.Error(w, "unhealthy", 503)
			return
		}
		io.WriteString(w, version)
	}))
}
func (f *fixture) approvedCandidate() ([]byte, [32]byte, bool) {
	return []byte(f.candidate), sha256.Sum256([]byte("new")), f.approved
}
func (f *fixture) switchHub(data []byte) error {
	f.switches++
	f.old = f.live
	f.start(string(data))
	return nil
}
func (f *fixture) healthy() bool {
	r, e := http.Get(f.server.URL + "/health")
	if e != nil {
		return false
	}
	defer r.Body.Close()
	b, e := io.ReadAll(r.Body)
	return e == nil && r.StatusCode == 200 && string(b) == f.live
}
func (f *fixture) restoreHub() error {
	if f.old == "" {
		return errors.New("missing old release")
	}
	f.start(f.old)
	return nil
}

type brokenSwitch struct{ *fixture }

func (f brokenSwitch) switchHub(data []byte) error {
	f.fixture.switchHub(data)
	f.start("broken")
	return nil
}

func TestOperatorFlow(t *testing.T) {
	m, e := asyncjobs.Open(t.Context(), filepath.Join(t.TempDir(), "jobs.db"), time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	f := &fixture{candidate: "new"}
	f.start("old")
	defer func() { f.server.Close() }()
	c := controller{m, f}
	check := func(action, want string) {
		t.Helper()
		if got := c.operate(t.Context(), action).Decision; got != want {
			t.Fatalf("%s: %s, want %s", action, got, want)
		}
	}
	check("request", "release_rejected")
	f.approved = true
	f.candidate = "modified"
	check("request", "release_rejected")
	f.candidate = "new"
	check("preview", "eligible")
	if f.switches != 0 {
		t.Fatal("unexpected switch")
	}
	c.executor = brokenSwitch{f}
	check("request", "rolled_back")
	if f.live != "old" || !f.healthy() {
		t.Fatal("old service unavailable")
	}
	c.executor = f
	check("request", "updated")
	if f.live != "new" || !f.healthy() {
		t.Fatal("new service unavailable")
	}
	c.executor = nil
	check("request", "executor_disabled")
	c.jobs = nil
	check("request", "unknown")
	for _, path := range []string{"/request?target=other", "/other", "/request"} {
		r := httptest.NewRequest("POST", path, strings.NewReader("arbitrary"))
		w := httptest.NewRecorder()
		c.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatal(path, w.Code)
		}
	}
}
