package main

import "errors"

// The coordinator owns this record and persists a successful claim under
// the workflow lock before returning a bundle or starting a model.
type jointLease struct {
	Seen    int64  `json:"seen"`
	Owner   string `json:"owner,omitempty"`
	Nonce   string `json:"nonce,omitempty"`
	Started bool   `json:"started,omitempty"`
}

func (l *jointLease) heartbeat(now int64) {
	if !l.Started && now > l.Seen {
		l.Seen = now
	}
}
func (l *jointLease) claim(now int64, mode, who, nonce string) error {
	if l.Started || l.Owner != "" || l.Nonce != "" || l.Seen <= 0 || now < l.Seen || !fleetID.MatchString(nonce) {
		return errors.New("终审已认领或认领记录无效")
	}
	owner := "runner"
	switch mode {
	case "auto":
		if now-l.Seen < 600 {
			owner = "controller"
		}
	case "assigned":
	default:
		return errors.New("未知终审策略")
	}
	if who != owner {
		return errors.New("未达到终审接管条件")
	}
	l.Owner, l.Nonce, l.Started = who, nonce, true
	return nil
}
