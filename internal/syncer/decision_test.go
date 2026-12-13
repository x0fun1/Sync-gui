package syncer

import (
	"fmt"
	"testing"
)

func TestFileMergeRules(t *testing.T) {
	local := func(at int, hash string) Snapshot {
		return Snapshot{Exists: true, Version: fmt.Sprintf("local:4:%d", at), ContentID: hash}
	}
	remote := func(at int, hash string) Snapshot {
		return Snapshot{Exists: true, Version: fmt.Sprintf("remote:opaque:id:4:%d", at), ContentID: hash}
	}
	empty := Snapshot{}
	first := Baseline{}
	paired := Baseline{Local: local(20, "old"), Remote: remote(20, "old")}
	for _, tc := range []struct {
		name        string
		base        Baseline
		left, right Snapshot
		want        Action
	}{
		{"empty local folder", first, empty, remote(10, "r"), ActionDownload},
		{"empty remote folder", first, local(10, "l"), empty, ActionUpload},
		{"new remote is newer", first, local(10, "l"), remote(11, "r"), ActionDownload},
		{"new local is newer", first, local(11, "l"), remote(10, "r"), ActionUpload},
		{"first tie", first, local(10, "l"), remote(10, "r"), ActionUpload},
		{"same bytes", first, local(10, "x"), remote(22, "x"), ActionNoop},
		{"only remote edited at equal time", paired, paired.Local, remote(20, "r"), ActionDownload},
		{"only local edited at equal time", paired, local(20, "l"), paired.Remote, ActionUpload},
		{"both edited at equal time", paired, local(25, "l"), remote(25, "r"), ActionUpload},
		{"local replaced with older file", paired, local(10, "l"), paired.Remote, ActionUpload},
		{"remote replaced with older file", paired, paired.Local, remote(10, "r"), ActionDownload},
		{"only cloud time advanced", paired, local(10, "l"), remote(40, "old"), ActionUpload},
		{"only local time advanced", paired, local(40, "old"), remote(10, "r"), ActionDownload},
		{"two time changes one cloud rewrite", paired, local(40, "old"), remote(40, "r"), ActionDownload},
		{"both metadata only", paired, local(10, "old"), remote(50, "old"), ActionNoop},
		{"same edit different times", paired, local(10, "same"), remote(50, "same"), ActionNoop},
		{"cloud metadata only plus local removal", paired, empty, remote(60, "old"), ActionDeleteRemote},
		{"local metadata only plus cloud removal", paired, local(60, "old"), empty, ActionDeleteLocal},
		{"two edits remote newer", paired, local(30, "l"), remote(31, "r"), ActionDownload},
		{"two edits local newer", paired, local(31, "l"), remote(30, "r"), ActionUpload},
		{"confirmed local deletion", paired, empty, paired.Remote, ActionDeleteRemote},
		{"confirmed remote deletion", paired, paired.Local, empty, ActionDeleteLocal},
		{"both deleted", paired, empty, empty, ActionNoop},
		{"local edit wins over deletion", paired, local(21, "new"), empty, ActionUpload},
		{"remote edit wins over deletion", paired, empty, remote(21, "new"), ActionDownload},
		{"partial legacy baseline", Baseline{Remote: paired.Remote}, empty, paired.Remote, ActionDownload},
		{"divergent legacy baseline", Baseline{Local: paired.Local, Remote: remote(30, "new")}, paired.Local, remote(30, "new"), ActionDownload},
		{"uncertain legacy deletion", Baseline{Local: paired.Local, Remote: remote(30, "new")}, empty, remote(30, "new"), ActionDownload},
		{"no hashes but remote newer", first, local(12, "l"), remote(15, ""), ActionDownload},
		{"no usable time and only remote edited", paired, paired.Local, remote(0, "r"), ActionDownload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if d := Resolve(tc.base, tc.left, tc.right); d.Action != tc.want {
				t.Fatalf("action %v, want %v", d.Action, tc.want)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	base := Baseline{
		Local:  Snapshot{Exists: true, Version: "local-old", ContentID: "old"},
		Remote: Snapshot{Exists: true, Version: "remote-old", ContentID: "old"},
	}
	localOld := base.Local
	remoteOld := base.Remote
	updatedLocal := Snapshot{Exists: true, Version: "local-new", ContentID: "local-new"}
	updatedRemote := Snapshot{Exists: true, Version: "remote-new", ContentID: "remote-new"}
	missing := Snapshot{}

	tests := []struct {
		name     string
		baseline Baseline
		local    Snapshot
		remote   Snapshot
		want     Action
	}{
		{name: "unchanged", baseline: base, local: localOld, remote: remoteOld, want: ActionNoop},
		{name: "local metadata only", baseline: base, local: Snapshot{Exists: true, Version: "local-retouched", ContentID: "old"}, remote: remoteOld, want: ActionNoop},
		{name: "remote metadata only", baseline: base, local: localOld, remote: Snapshot{Exists: true, Version: "remote-retouched", ContentID: "old"}, want: ActionNoop},
		{name: "local update", baseline: base, local: updatedLocal, remote: remoteOld, want: ActionUpload},
		{name: "remote update", baseline: base, local: localOld, remote: updatedRemote, want: ActionDownload},
		{name: "local delete", baseline: base, local: missing, remote: remoteOld, want: ActionDeleteRemote},
		{name: "remote delete", baseline: base, local: localOld, remote: missing, want: ActionDeleteLocal},
		{name: "same concurrent update", baseline: base, local: updatedLocal, remote: Snapshot{Exists: true, Version: "remote-new", ContentID: "local-new"}, want: ActionNoop},
		{name: "divergent concurrent update", baseline: base, local: updatedLocal, remote: updatedRemote, want: ActionUpload},
		{name: "new local file", local: updatedLocal, want: ActionUpload},
		{name: "new remote file", remote: updatedRemote, want: ActionDownload},
		{name: "new divergent files", local: updatedLocal, remote: updatedRemote, want: ActionUpload},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := Resolve(test.baseline, test.local, test.remote)
			if got.Action != test.want {
				t.Fatalf("Resolve() action = %v, want %v", got.Action, test.want)
			}
		})
	}
}

func TestResolveUsesSideSpecificVersionAndSharedContentID(t *testing.T) {
	baseline := Baseline{
		Local:  Snapshot{Exists: true, Version: "local-version-1", ContentID: "hash-1"},
		Remote: Snapshot{Exists: true, Version: "remote-version-1", ContentID: "hash-1"},
	}
	local := Snapshot{Exists: true, Version: "local-version-2", ContentID: "hash-2"}
	remote := Snapshot{Exists: true, Version: "remote-version-2", ContentID: "hash-2"}

	decision := Resolve(baseline, local, remote)
	if decision.Action != ActionNoop {
		t.Fatalf("identical content updates = %v, want %v", decision.Action, ActionNoop)
	}
	if decision.Baseline != (Baseline{Local: local, Remote: remote}) {
		t.Fatalf("baseline = %#v, want current side-specific versions", decision.Baseline)
	}
}

func TestResolvePrefersLocalWhenBothTimesUnavailable(t *testing.T) {
	baseline := Baseline{
		Local:  Snapshot{Exists: true, Version: "local-old"},
		Remote: Snapshot{Exists: true, Version: "remote-old"},
	}
	local := Snapshot{Exists: true, Version: "local-new"}
	remote := Snapshot{Exists: true, Version: "remote-new"}

	decision := Resolve(baseline, local, remote)
	if decision.Action != ActionUpload {
		t.Fatalf("unverifiable concurrent changes = %v, want %v", decision.Action, ActionUpload)
	}
}
