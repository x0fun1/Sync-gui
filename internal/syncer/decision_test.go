package syncer

import "testing"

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
		{name: "divergent concurrent update", baseline: base, local: updatedLocal, remote: updatedRemote, want: ActionConflict},
		{name: "new local file", local: updatedLocal, want: ActionUpload},
		{name: "new remote file", remote: updatedRemote, want: ActionDownload},
		{name: "new divergent files", local: updatedLocal, remote: updatedRemote, want: ActionConflict},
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

func TestResolveTreatsUnverifiableConcurrentChangesAsConflict(t *testing.T) {
	baseline := Baseline{
		Local:  Snapshot{Exists: true, Version: "local-old"},
		Remote: Snapshot{Exists: true, Version: "remote-old"},
	}
	local := Snapshot{Exists: true, Version: "local-new"}
	remote := Snapshot{Exists: true, Version: "remote-new"}

	decision := Resolve(baseline, local, remote)
	if decision.Action != ActionConflict {
		t.Fatalf("unverifiable concurrent changes = %v, want %v", decision.Action, ActionConflict)
	}
}
