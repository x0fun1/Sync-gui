package desktop

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEnableChecksImmediatelyWithHourlyPolling(t *testing.T) {
	s, _ := testService(t)
	local, cloud := t.TempDir(), t.TempDir()
	addAlias(t, s, cloud)
	if err := s.SaveTask(TaskRequest{Name: "startup", LocalRoot: local, RemoteName: "qa-target", PollSeconds: 3600, ConfirmDeletes: true}); err != nil {
		t.Fatal(err)
	}
	id := s.Status().Tasks[0].ID
	waitScan := func(want uint64) time.Time {
		t.Helper()
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			status := s.Status()
			if checked := status.Checked[id]; !checked.IsZero() && s.store.ScanNumber(id) == want {
				return checked
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("expected scan %d immediately, got %d, issues: %v", want, s.store.ScanNumber(id), s.Status().Issues)
		return time.Time{}
	}
	waitScan(1)
	for i, name := range []string{"first.txt", "second.txt"} {
		if err := s.SetEnabled(id, false); err != nil {
			t.Fatal(err)
		}
		if !s.Status().Checked[id].IsZero() {
			t.Fatal("pause retained the previous check time")
		}
		if err := os.WriteFile(filepath.Join(cloud, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		// Hold every transfer slot. Discovery must still run before any upload
		// or download can start, without waiting for the one-hour timer.
		for range cap(s.slots) {
			s.slots <- struct{}{}
		}
		start := time.Now()
		if err := s.SetEnabled(id, true); err != nil {
			t.Fatal(err)
		}
		want := uint64(i + 2)
		checked := waitScan(want)
		if checked.Before(start) {
			t.Fatal("stale check timestamp after resume")
		}
		if ok, err := s.store.RemoteListed(t.Context(), id, name); err != nil || !ok {
			t.Fatalf("missing discovery %s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(local, name)); !os.IsNotExist(err) {
			t.Fatal("transferred with no free slot")
		}
		t.Logf("resume %d: cloud change indexed in %v with all transfer slots occupied", i+1, checked.Sub(start).Round(time.Millisecond))
		for range cap(s.slots) {
			<-s.slots
		}
		awaitFile(t, s, filepath.Join(local, name), name)
		if err := s.SetEnabled(id, true); err != nil {
			t.Fatal(err)
		}
		if got := s.store.ScanNumber(id); got != want {
			t.Fatalf("duplicate check on enable: got %d, want %d", got, want)
		}
	}
}
