package syncer

type Snapshot struct {
	Exists    bool
	Version   string
	ContentID string
}

type Baseline struct {
	Local  Snapshot
	Remote Snapshot
}

type Action uint8

const (
	ActionNoop Action = iota
	ActionUpload
	ActionDownload
	ActionDeleteLocal
	ActionDeleteRemote
)

type Decision struct {
	Action   Action
	Baseline Baseline
}

func (base Baseline) Diverged() bool {
	if !base.Local.Exists || !base.Remote.Exists {
		return base.Local.Exists != base.Remote.Exists
	}
	if base.Local.ContentID != "" && base.Remote.ContentID != "" {
		return base.Local.ContentID != base.Remote.ContentID
	}
	return DifferentSizes(base.Local, base.Remote)
}

func Resolve(baseline Baseline, local, remote Snapshot) Decision {
	localChanged := !SameVersion(local, baseline.Local)
	remoteChanged := !SameVersion(remote, baseline.Remote)
	paired := baseline.Local.Exists && baseline.Remote.Exists && !baseline.Diverged()

	switch {
	case !local.Exists && !remote.Exists:
		return Decision{Action: ActionNoop}
	case !local.Exists:
		if paired && !remoteChanged {
			return Decision{Action: ActionDeleteRemote}
		}
		return Decision{Action: ActionDownload}
	case !remote.Exists:
		if paired && !localChanged {
			return Decision{Action: ActionDeleteLocal}
		}
		return Decision{Action: ActionUpload}
	}

	current := Baseline{Local: local, Remote: remote}
	if sameContent(local, remote) {
		return Decision{Action: ActionNoop, Baseline: current}
	}
	if paired && !remoteChanged && remote.ContentID == "" && sameContent(local, baseline.Local) {
		return Decision{Action: ActionNoop, Baseline: current}
	}
	if paired && !localChanged && !remoteChanged && !current.Diverged() {
		return Decision{Action: ActionNoop, Baseline: baseline}
	}

	localMeta, localOK := local.Metadata()
	remoteMeta, remoteOK := remote.Metadata()
	if localOK && remoteOK && localMeta.ModifiedNS != 0 && remoteMeta.ModifiedNS != 0 {
		if remoteMeta.ModifiedNS > localMeta.ModifiedNS {
			return Decision{Action: ActionDownload}
		}
		if localMeta.ModifiedNS > remoteMeta.ModifiedNS {
			return Decision{Action: ActionUpload}
		}
	}
	if paired && remoteChanged && !localChanged {
		return Decision{Action: ActionDownload}
	}
	return Decision{Action: ActionUpload}
}

func SameVersion(left, right Snapshot) bool {
	if left.Exists != right.Exists {
		return false
	}
	if !left.Exists {
		return true
	}
	return left.Version == right.Version && (left.ContentID == "" || right.ContentID == "" || left.ContentID == right.ContentID)
}

func ConfirmedVersion(now, expected Snapshot) bool {
	return SameVersion(now, expected) && (expected.ContentID == "" || now.ContentID != "")
}

func sameContent(left, right Snapshot) bool {
	return left.Exists && right.Exists && left.ContentID != "" && left.ContentID == right.ContentID && !DifferentSizes(left, right)
}

func DifferentSizes(left, right Snapshot) bool {
	a, okA := left.Metadata()
	b, okB := right.Metadata()
	return okA && okB && a.Size >= 0 && b.Size >= 0 && a.Size != b.Size
}
