package syncer

import "strings"

type Snapshot struct {
	Exists    bool
	Version   string
	ContentID string
	FileID    uint64 `json:"fileID,omitempty"`
	Changed   int64  `json:"changed,omitempty"`
}

type Baseline struct {
	Local  Snapshot
	Remote Snapshot
	// The backend accepted a delete but the follow-up stat was inconclusive.
	RemoteDeletePending bool `json:"remoteDeletePending,omitempty"`
}

type Action uint8

const (
	ActionNoop Action = iota
	ActionUpload
	ActionDownload
	ActionDeleteLocal
	ActionDeleteRemote
)

func (action Action) ActivityName() string {
	switch action {
	case ActionUpload:
		return "upload"
	case ActionDownload:
		return "download"
	case ActionDeleteRemote:
		return "deleteRemote"
	case ActionDeleteLocal:
		return "deleteLocal"
	default:
		return ""
	}
}

type Decision struct {
	Action   Action
	Baseline Baseline
}

func (base Baseline) Diverged() bool {
	if !base.Local.Exists || !base.Remote.Exists {
		return base.Local.Exists != base.Remote.Exists
	}
	return comparableHashes(base.Local.ContentID, base.Remote.ContentID) && base.Local.ContentID != base.Remote.ContentID || DifferentSizes(base.Local, base.Remote)
}

func comparableHashes(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	left, _, typedA := strings.Cut(a, ":")
	right, _, typedB := strings.Cut(b, ":")
	return (!typedA && !typedB) || (typedA && typedB && left == right)
}

func (base Baseline) paired() bool {
	return base.Local.Exists && base.Remote.Exists && !base.Diverged()
}

// Hash only an affected object when its backend supplies no digest and a write or deletion
// may discard information. A download can verify the received bytes in its staging file.
func HashReference(base Baseline, local, remote Snapshot, action Action) string {
	if !remote.Exists || remote.ContentID != "" || action == ActionNoop {
		return ""
	}
	if local.Exists && action == ActionUpload && !DifferentSizes(local, remote) {
		return local.ContentID
	}
	if base.paired() && !DifferentSizes(remote, base.Local) &&
		(!local.Exists || contentChanged(local, base.Local, base.Remote)) {
		return base.Local.ContentID
	}
	return ""
}

// Hashes identify changes relative to the last successful pair. They cannot order two edits.
func contentChanged(current, before, peer Snapshot) bool {
	if current.Exists != before.Exists {
		return true
	}
	if !current.Exists {
		return false
	}
	if DifferentSizes(current, before) {
		return true
	}
	for _, prior := range []string{before.ContentID, peer.ContentID} {
		if comparableHashes(current.ContentID, prior) {
			return current.ContentID != prior
		}
	}
	return !SameVersion(current, before)
}

// A newly available hash can identify a replacement even when the prior
// remote snapshot had only metadata and the same name, size and time.
func (base Baseline) SameRemoteObject(remote Snapshot) bool {
	return SameVersion(remote, base.Remote) && !contentChanged(remote, base.Remote, base.Local)
}

func Resolve(baseline Baseline, local, remote Snapshot) Decision {
	paired := baseline.paired()
	localChanged := !paired || contentChanged(local, baseline.Local, baseline.Remote)
	remoteChanged := !paired || contentChanged(remote, baseline.Remote, baseline.Local)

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
	switch {
	case !localChanged && !remoteChanged && !current.Diverged():
		return Decision{Action: ActionNoop, Baseline: current}
	case localChanged && !remoteChanged:
		return Decision{Action: ActionUpload}
	case remoteChanged && !localChanged:
		return Decision{Action: ActionDownload}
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
	return Decision{Action: ActionUpload}
}

func SameVersion(left, right Snapshot) bool {
	if left.Exists != right.Exists {
		return false
	}
	if !left.Exists {
		return true
	}
	return SameMetadata(left, right) && (left.ContentID == "" || right.ContentID == "" || left.ContentID == right.ContentID)
}

func SameMetadata(left, right Snapshot) bool {
	return left.Exists == right.Exists && (!left.Exists || (left.Version == right.Version && left.FileID == right.FileID && left.Changed == right.Changed))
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
