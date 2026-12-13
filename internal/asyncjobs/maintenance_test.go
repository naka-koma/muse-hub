package asyncjobs

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestMaintenanceAdmissionAndCounts(t *testing.T) {
	m := openTestManager(t, filepath.Join(t.TempDir(), "jobs.db"), time.Minute)
	ctx := t.Context()
	_, _, err := m.InspectIdle(ctx, func() error {
		_, _, e := m.InspectIdle(ctx, func() error { t.Fatal("double reservation"); return nil })
		if !errors.Is(e, ErrMaintenanceBusy) {
			t.Fatal(e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.store.conn.ExecContext(ctx, "INSERT INTO image_jobs(id,body,owner,status) VALUES('a','','one','queued'),('b','','two','running')")
	if err != nil {
		t.Fatal(err)
	}
	q, r, err := m.InspectIdle(ctx, func() error { t.Fatal("busy switch"); return nil })
	if q != 1 || r != 1 || !errors.Is(err, ErrMaintenanceBusy) {
		t.Fatal(q, r, err)
	}
	_, err = m.store.conn.ExecContext(ctx, "UPDATE image_jobs SET status='unexpected'")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = m.InspectIdle(ctx, func() error { t.Fatal("unknown switch"); return nil })
	if !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}
