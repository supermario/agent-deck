package web

import (
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The phone's transcript, voice and stream views look one session up on
// every poll, and loadMobileInstance reloads every session from the database
// to do it. For those read-only views the loaded sessions are kept while the
// storage revision (last_modified) stands still, for up to loadedReuseFor,
// like the snapshot builds (see SessionDataService.LoadMenuSnapshot). Anything
// that acts on a session (send, revive) still uses loadMobileInstance.
var mobileView struct {
	mu        sync.Mutex
	instances []*session.Instance
	rev       int64
	profile   string
	at        time.Time
}

func (s *Server) loadMobileInstanceView(id string) (*session.Instance, error) {
	profile := session.GetEffectiveProfile(s.cfg.Profile)
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		return nil, err
	}
	defer func() { _ = storage.Close() }()

	var rev int64
	if ts, err := storage.GetUpdatedAt(); err == nil && !ts.IsZero() {
		rev = ts.UnixNano()
	}
	now := time.Now()

	mobileView.mu.Lock()
	defer mobileView.mu.Unlock()
	reuse := mobileView.instances != nil && rev != 0 && rev == mobileView.rev &&
		profile == mobileView.profile && now.Sub(mobileView.at) < loadedReuseFor
	if !reuse {
		instances, _, err := storage.LoadWithGroups()
		if err != nil {
			return nil, err
		}
		mobileView.instances, mobileView.rev, mobileView.profile, mobileView.at = instances, rev, profile, now
	}
	for _, inst := range mobileView.instances {
		if inst.ID == id {
			return inst, nil
		}
	}
	return nil, nil
}
