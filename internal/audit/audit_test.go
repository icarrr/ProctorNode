package audit

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/icarrr/proctornode/internal/database"
)

func TestRecordAndList(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	l := New(db)

	l.Record(ctx, "admin", ActionApproveDevice, "PC-001", "room=Room A", "")
	l.Record(ctx, "admin", ActionCreateRoom, "Room A", "", "")
	l.Record(ctx, "op", ActionLoginFailed, "op", "", ResultFailure)

	all, err := l.List(ctx, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].Action != ActionLoginFailed {
		t.Fatalf("expected 3 entries newest first, got %+v", all)
	}
	if all[2].Result != ResultSuccess {
		t.Fatalf("default result = %q", all[2].Result)
	}

	byActor, _ := l.List(ctx, Filter{Actor: "admin"})
	if len(byActor) != 2 {
		t.Fatalf("actor filter: %d entries", len(byActor))
	}
	byQuery, _ := l.List(ctx, Filter{Query: "Room A"})
	if len(byQuery) != 2 {
		t.Fatalf("query filter: %d entries", len(byQuery))
	}
	page, _ := l.List(ctx, Filter{BeforeID: all[0].ID, Limit: 1})
	if len(page) != 1 || page[0].ID != all[1].ID {
		t.Fatalf("pagination: %+v", page)
	}
}
