package web

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

type countingStorage struct {
	*fakeStorage
	loads int
}

func (c *countingStorage) LoadWithGroups() ([]*session.Instance, []*session.GroupData, error) {
	c.loads++
	return c.fakeStorage.LoadWithGroups()
}

// Builds reuse the loaded sessions while the storage revision stands still,
// and reload once it moves.
func TestSessionDataService_ReusesSessionsWhileStorageUnchanged(t *testing.T) {
	inst := session.NewInstanceWithGroupAndTool("one", "/tmp/a", "work", "claude")
	inst.ID = "sess-one"
	store := &countingStorage{fakeStorage: &fakeStorage{
		instances: []*session.Instance{inst},
		groups:    []*session.GroupData{{Name: "work", Path: "work", Expanded: true}},
		updatedAt: time.Unix(100, 0),
	}}
	svc := &SessionDataService{
		profile:     "p",
		openStorage: func(string) (storageLoader, error) { return store, nil },
	}

	for i := 0; i < 5; i++ {
		snap, err := svc.LoadMenuSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Items) == 0 {
			t.Fatal("empty snapshot")
		}
	}
	if store.loads != 1 {
		t.Fatalf("unchanged storage: %d loads over 5 builds, want 1", store.loads)
	}

	store.updatedAt = time.Unix(200, 0)
	if _, err := svc.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}
	if store.loads != 2 {
		t.Fatalf("after a storage change: %d loads, want 2", store.loads)
	}
}
