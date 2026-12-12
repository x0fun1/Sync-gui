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
	ActionConflict
)

type Decision struct {
	Action   Action
	Baseline Baseline
}

func Resolve(baseline Baseline, local, remote Snapshot) Decision {
	localChanged := !sameVersion(local, baseline.Local)
	remoteChanged := !sameVersion(remote, baseline.Remote)

	switch {
	case !localChanged && !remoteChanged:
		return Decision{Action: ActionNoop, Baseline: baseline}
	case localChanged && !remoteChanged:
		if sameContent(local, baseline.Remote) {
			return Decision{Action: ActionNoop, Baseline: Baseline{Local: local, Remote: baseline.Remote}}
		}
		if local.Exists {
			return Decision{Action: ActionUpload}
		}
		return Decision{Action: ActionDeleteRemote}
	case !localChanged && remoteChanged:
		if sameContent(baseline.Local, remote) {
			return Decision{Action: ActionNoop, Baseline: Baseline{Local: baseline.Local, Remote: remote}}
		}
		if remote.Exists {
			return Decision{Action: ActionDownload}
		}
		return Decision{Action: ActionDeleteLocal}
	case sameContent(local, remote):
		return Decision{Action: ActionNoop, Baseline: Baseline{Local: local, Remote: remote}}
	default:
		return Decision{Action: ActionConflict}
	}
}

func sameVersion(left, right Snapshot) bool {
	if left.Exists != right.Exists {
		return false
	}
	if !left.Exists {
		return true
	}
	if left.Version != right.Version {
		return false
	}
	return left.ContentID == "" || right.ContentID == "" || left.ContentID == right.ContentID
}

func sameContent(left, right Snapshot) bool {
	if left.Exists != right.Exists {
		return false
	}
	if !left.Exists {
		return true
	}
	return left.ContentID != "" && left.ContentID == right.ContentID
}
