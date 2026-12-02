package beads

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"time"

	beadslib "github.com/steveyegge/beads"
)

// pairReplacementStorage models native direct metadata replacement only for
// the paired-CAS fixture. The shared lifecycle fake retains merge semantics.
type pairReplacementStorage struct{ *nativeDoltMemStorage }

func (s *pairReplacementStorage) RunInTransaction(ctx context.Context, message string, fn func(beadslib.Transaction) error) error {
	return s.nativeDoltMemStorage.RunInTransaction(ctx, message, func(tx beadslib.Transaction) error {
		return fn(pairReplacementTx{Transaction: tx, storage: s.nativeDoltMemStorage})
	})
}

type pairReplacementTx struct {
	beadslib.Transaction
	storage *nativeDoltMemStorage
}

func TestNativeBlockerPairFixtureSeparatesMergeAndReplacement(t *testing.T) {
	base := newNativeDoltMemStorage()
	row, err := base.store.Create(Bead{Title: "blocked", Metadata: map[string]string{"keep": "yes", "remove": "old"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := base.UpdateIssue(ctx, row.ID, map[string]interface{}{nativeDoltMergeMetadataOp: json.RawMessage(`{"added":"new"}`)}, ""); err != nil {
		t.Fatal(err)
	}
	merged, err := base.store.Get(row.ID)
	if err != nil || merged.Metadata["keep"] != "yes" || merged.Metadata["remove"] != "old" || merged.Metadata["added"] != "new" {
		t.Fatalf("merge = %#v, %v", merged.Metadata, err)
	}
	storage := &pairReplacementStorage{base}
	if err := storage.RunInTransaction(ctx, "replacement", func(tx beadslib.Transaction) error {
		return tx.UpdateIssue(ctx, row.ID, map[string]interface{}{"metadata": json.RawMessage(`{"keep":"yes","added":"new"}`)}, "")
	}); err != nil {
		t.Fatal(err)
	}
	replaced, err := base.store.Get(row.ID)
	if err != nil || !maps.Equal(replaced.Metadata, map[string]string{"keep": "yes", "added": "new"}) {
		t.Fatalf("replacement = %#v, %v", replaced.Metadata, err)
	}
}

func TestCachingStoreForwardsAtomicBlockerPair(t *testing.T) {
	backing := newNativeDoltStoreForTest(&pairReplacementStorage{newNativeDoltMemStorage()})
	row, err := backing.Create(Bead{Title: "blocked", Metadata: map[string]string{
		"gc.blocked_on": "wait", "gc.blocker.v2": `{"version":2}`,
		"gc.routed_to": "worker", "gc.next_owner": "owner", "sibling": "keep",
	}})
	if err != nil {
		t.Fatal(err)
	}
	row, err = backing.Get(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	notifications := 0
	cache := NewCachingStoreForTest(backing, func(string, string, json.RawMessage) { notifications++ })
	if _, err := cache.Get(row.ID); err != nil {
		t.Fatal(err)
	}
	title := "updated elsewhere"
	if err := backing.Update(row.ID, UpdateOpts{Title: &title}); err != nil {
		t.Fatal(err)
	}
	snapshot := BlockerPairSnapshot{Revision: row.Revision, Text: "wrong", Typed: `{"version":2}`, Route: "worker", Owner: "owner"}
	if ok, err := cache.ClearBlockerPairIfMatch(row.ID, snapshot); err != nil || ok {
		t.Fatalf("refused = (%v, %v)", ok, err)
	}
	if notifications != 0 {
		t.Fatalf("refusal emitted %d notifications", notifications)
	}
	refreshed, err := cache.Get(row.ID)
	if err != nil || refreshed.Title != title {
		t.Fatalf("refusal did not evict stale row: %+v, %v", refreshed, err)
	}
	snapshot.Revision = refreshed.Revision
	snapshot.Text = "wait"
	if ok, err := cache.ClearBlockerPairIfMatch(row.ID, snapshot); err != nil || !ok {
		t.Fatalf("clear = (%v, %v)", ok, err)
	}
	got, err := cache.Get(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Metadata["gc.blocked_on"]; ok {
		t.Fatalf("text survived: %#v", got.Metadata)
	}
	if _, ok := got.Metadata["gc.blocker.v2"]; ok || got.Metadata["sibling"] != "keep" {
		t.Fatalf("pair/sibling: %#v", got.Metadata)
	}
	if notifications != 1 {
		t.Fatalf("success emitted %d notifications, want 1", notifications)
	}
	unsupported := NewCachingStoreForTest(NewMemStore(), nil)
	if ok, err := unsupported.ClearBlockerPairIfMatch("row", snapshot); ok || !IsConditionalWriteUnsupported(err) {
		t.Fatalf("unsupported = (%v, %v)", ok, err)
	}
}

func (tx pairReplacementTx) UpdateIssue(ctx context.Context, id string, updates map[string]interface{}, actor string) error {
	if _, direct := updates["metadata"]; !direct || len(updates) != 1 {
		return tx.Transaction.UpdateIssue(ctx, id, updates, actor)
	}
	opts, err := nativeDoltMemUpdateOpts(updates)
	if err != nil {
		return err
	}
	m := tx.storage.store
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.beads {
		if m.beads[i].ID == id {
			m.beads[i].Metadata = maps.Clone(opts.Metadata)
			m.beads[i].Revision++
			m.beads[i].UpdatedAt = time.Now()
			return nil
		}
	}
	return fmt.Errorf("bead %q: %w", id, ErrNotFound)
}

func TestNativeBlockerPairCASRequiresExactSnapshot(t *testing.T) {
	store := newNativeDoltStoreForTest(&pairReplacementStorage{newNativeDoltMemStorage()})
	created, err := store.Create(Bead{Title: "blocked", Metadata: map[string]string{
		"gc.blocked_on": "wait", "gc.blocker.v2": `{"version":2}`,
		"gc.routed_to": "deal-executor", "gc.next_owner": "deal-executor",
		"unrelated": "keep",
	}})
	if err != nil {
		t.Fatal(err)
	}
	current, err := store.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := BlockerPairSnapshot{
		Revision: current.Revision, Text: "wait", Typed: `{"version":2}`,
		Route: "deal-executor", Owner: "deal-executor",
	}
	if ok, err := store.ClearBlockerPairIfMatch(created.ID, BlockerPairSnapshot{
		Revision: snapshot.Revision, Text: "foreign", Typed: snapshot.Typed,
		Route: snapshot.Route, Owner: snapshot.Owner,
	}); err != nil || ok {
		t.Fatalf("foreign evidence CAS = (%v, %v), want conflict", ok, err)
	}
	if ok, err := store.ClearBlockerPairIfMatch(created.ID, snapshot); err != nil || !ok {
		t.Fatalf("exact CAS = (%v, %v), want swapped", ok, err)
	}
	readback, err := store.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := readback.Metadata["gc.blocked_on"]; ok {
		t.Fatal("blocker text survived atomic release")
	}
	if _, ok := readback.Metadata["gc.blocker.v2"]; ok {
		t.Fatal("typed blocker survived atomic release")
	}
	if readback.Metadata["unrelated"] != "keep" {
		t.Fatalf("sibling metadata changed: %#v", readback.Metadata)
	}
	if ok, err := store.ClearBlockerPairIfMatch(created.ID, snapshot); err != nil || ok {
		t.Fatalf("duplicate CAS = (%v, %v), want conflict", ok, err)
	}
}

func TestNativeBlockerPairCASRejectsStaleRevisionAndHold(t *testing.T) {
	store := newNativeDoltStoreForTest(newNativeDoltMemStorage())
	created, err := store.Create(Bead{Title: "blocked", Metadata: map[string]string{
		"gc.blocked_on": "wait", "gc.blocker.v2": `{"version":2}`,
		"gc.routed_to": "deal-executor", "gc.next_owner": "deal-executor",
	}})
	if err != nil {
		t.Fatal(err)
	}
	current, err := store.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := BlockerPairSnapshot{
		Revision: current.Revision, Text: "wait", Typed: `{"version":2}`,
		Route: "deal-executor", Owner: "deal-executor",
	}
	title := "new revision"
	if err := store.Update(created.ID, UpdateOpts{Title: &title}); err != nil {
		t.Fatal(err)
	}
	pre, err := store.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pre.Revision <= snapshot.Revision {
		t.Fatalf("fixture revision did not advance: before=%d after=%d", snapshot.Revision, pre.Revision)
	}
	if pre.Metadata["gc.blocked_on"] != "wait" || pre.Metadata["gc.blocker.v2"] != snapshot.Typed {
		t.Fatalf("fixture pre-state lost blocker before stale CAS: %#v", pre.Metadata)
	}
	if ok, err := store.ClearBlockerPairIfMatch(created.ID, snapshot); err != nil || ok {
		t.Fatalf("stale revision CAS = (%v, %v), want conflict", ok, err)
	}
	fresh, err := store.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fresh.Metadata, pre.Metadata) {
		t.Fatalf("stale refusal changed metadata: before=%#v after=%#v", pre.Metadata, fresh.Metadata)
	}
	snapshot.Revision = fresh.Revision
	if err := store.Update(created.ID, UpdateOpts{Labels: []string{"hold:mayor"}}); err != nil {
		t.Fatal(err)
	}
	held, err := store.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if held.Metadata["gc.blocked_on"] != "wait" || held.Metadata["gc.blocker.v2"] != snapshot.Typed {
		t.Fatalf("fixture pre-state lost blocker before held CAS: %#v", held.Metadata)
	}
	snapshot.Revision = held.Revision
	if ok, err := store.ClearBlockerPairIfMatch(created.ID, snapshot); err != nil || ok {
		t.Fatalf("held parent CAS = (%v, %v), want conflict", ok, err)
	}
	readback, err := store.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(readback.Metadata, held.Metadata) {
		t.Fatalf("held refusal changed metadata: before=%#v after=%#v", held.Metadata, readback.Metadata)
	}
}

// Every mismatch must preserve both keys, independently of revision fencing.
func TestNativeBlockerPairCASRefusesEveryAuthorityMismatch(t *testing.T) {
	for _, name := range []string{"text", "typed", "route", "owner", "gate", "assignee", "closed", "hold:mayor", "hold:external"} {
		t.Run(name, func(t *testing.T) {
			store := newNativeDoltStoreForTest(newNativeDoltMemStorage())
			created, err := store.Create(Bead{Title: "blocked", Metadata: map[string]string{
				"gc.blocked_on": "wait", "gc.blocker.v2": `{"version":2}`,
				"gc.routed_to": "worker", "gc.next_owner": "owner", "workflow.gate_id": "gate",
			}})
			if err != nil {
				t.Fatal(err)
			}
			snapshot := BlockerPairSnapshot{Text: "wait", Typed: `{"version":2}`, Route: "worker", Owner: "owner", GateID: "gate"}
			switch name {
			case "text":
				snapshot.Text = "other"
			case "typed":
				snapshot.Typed = `{"version":3}`
			case "route":
				snapshot.Route = "other"
			case "owner":
				snapshot.Owner = "other"
			case "gate":
				snapshot.GateID = "other"
			case "assignee":
				assignee := "someone"
				if err := store.Update(created.ID, UpdateOpts{Assignee: &assignee}); err != nil {
					t.Fatal(err)
				}
			case "closed":
				if err := store.Close(created.ID); err != nil {
					t.Fatal(err)
				}
			default:
				if err := store.Update(created.ID, UpdateOpts{Labels: []string{name}}); err != nil {
					t.Fatal(err)
				}
			}
			current, err := store.Get(created.ID)
			if err != nil {
				t.Fatal(err)
			}
			snapshot.Revision = current.Revision
			if ok, err := store.ClearBlockerPairIfMatch(created.ID, snapshot); err != nil || ok {
				t.Fatalf("mismatch CAS = (%v, %v), want refusal", ok, err)
			}
			got, err := store.Get(created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Metadata["gc.blocked_on"] != "wait" || got.Metadata["gc.blocker.v2"] != `{"version":2}` {
				t.Fatalf("refusal changed pair: %#v", got.Metadata)
			}
		})
	}
}
