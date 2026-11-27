package customfields

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/pkg/modulekit"
)

// The extensions read-modify-write must not carry forward a value that a
// concurrent purge or erasure removed between its read and its write
// (ADR 0010 §3). The seam pauses a module's Update after its read; the purge
// or erasure runs in that window; the Update then resumes. The pause ends when
// the other operation finishes or after a bound, whichever is first: with the
// row lock the other operation cannot finish while the Update holds the row.
//
// On PostgreSQL the guarantee is the FOR UPDATE in lockedRows; removing it
// makes TestCustomFieldMergeCannotUndoErasure fail. On SQLite the transaction
// is serializable: the stale Update fails as a conflict instead of
// overwriting, which these tests accept.

const raceRounds = 5

func pauseFirstMerge(w *world, readDone chan<- struct{}, otherDone <-chan struct{}) {
	var once sync.Once
	w.store.SetAfterExtensionsRead(func(op string) {
		if op != "merge" {
			return
		}
		once.Do(func() {
			close(readDone)
			select {
			case <-otherDone:
			case <-time.After(300 * time.Millisecond):
			}
		})
	})
}

func checkRaceResult(t *testing.T, round int, updateErr error) {
	t.Helper()
	if updateErr != nil && !storage.IsConflict(updateErr) {
		t.Fatalf("round %d: the concurrent Update failed with a non-conflict error: %v", round, updateErr)
	}
}

func TestCustomFieldMergeCannotUndoErasure(t *testing.T) {
	w := openWorld(t)
	for round := range raceRounds {
		ctx := tctx(fmt.Sprintf("erase-%d", round))
		w.put(t, ctx, "old_national_id", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
		w.put(t, ctx, "cohort", FieldInput{Type: modulekit.SettingString})
		if err := w.store.Create(ctx, &Person{ID: "p", Extensions: ext(t, map[string]any{"old_national_id": "2900", "cohort": "a"})}); err != nil {
			t.Fatal(err)
		}
		// The personal value is now hidden: the Update below carries it forward.
		if _, err := w.svc.Delete(ctx, "admin", modID, "person", "old_national_id"); err != nil {
			t.Fatal(err)
		}
		readDone, eraseDone := make(chan struct{}), make(chan struct{})
		pauseFirstMerge(w, readDone, eraseDone)
		var updateErr, eraseErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			updateErr = w.store.Update(ctx, &Person{}, map[string]any{"extensions": ext(t, map[string]any{"cohort": "b"})}, modulekit.Where("id", "p"))
		})
		wg.Go(func() {
			<-readDone
			eraseErr = storage.Retry(ctx, storage.DefaultRetry, func() error {
				return w.store.Update(ctx, &Person{}, map[string]any{"extensions": modulekit.ErasePersonalFields}, modulekit.Where("id", "p"))
			}, nil)
			close(eraseDone)
		})
		wg.Wait()
		w.store.SetAfterExtensionsRead(nil)
		if eraseErr != nil {
			t.Fatalf("round %d: erasure: %v", round, eraseErr)
		}
		checkRaceResult(t, round, updateErr)
		if got := rawBlob(t, w, fmt.Sprintf("erase-%d", round), "p"); got["old_national_id"] != nil {
			t.Fatalf("round %d: the merge carried an erased value forward: %v (update err %v)", round, got, updateErr)
		}
	}
}

func TestCustomFieldMergeCannotResurrectPurgedValues(t *testing.T) {
	w := openWorld(t)
	for round := range raceRounds {
		tenantID := fmt.Sprintf("purge-%d", round)
		ctx := tctx(tenantID)
		w.put(t, ctx, "sponsor", FieldInput{Type: modulekit.SettingString})
		w.put(t, ctx, "cohort", FieldInput{Type: modulekit.SettingString})
		if err := w.store.Create(ctx, &Person{ID: "p", Extensions: ext(t, map[string]any{"sponsor": "acme", "cohort": "a"})}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.svc.Delete(ctx, "admin", modID, "person", "sponsor"); err != nil {
			t.Fatal(err)
		}
		readDone, purgeDone := make(chan struct{}), make(chan struct{})
		pauseFirstMerge(w, readDone, purgeDone)
		var updateErr, purgeErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			updateErr = w.store.Update(ctx, &Person{}, map[string]any{"extensions": ext(t, map[string]any{"cohort": "b"})}, modulekit.Where("id", "p"))
		})
		wg.Go(func() {
			<-readDone
			_, purgeErr = w.svc.Purge(context.WithoutCancel(ctx), "admin", modID, "person", "sponsor")
			close(purgeDone)
		})
		wg.Wait()
		w.store.SetAfterExtensionsRead(nil)
		if purgeErr != nil {
			t.Fatalf("round %d: purge: %v", round, purgeErr)
		}
		checkRaceResult(t, round, updateErr)
		if got := rawBlob(t, w, tenantID, "p"); got["sponsor"] != nil {
			t.Fatalf("round %d: purged value back in the row: %v (update err %v)", round, got, updateErr)
		}
		// After the quarantine the key is freed, and a new field under it
		// starts empty.
		w.clock.Advance(2*testTTL + time.Second)
		if res, err := w.svc.Purge(ctx, "admin", modID, "person", "sponsor"); err != nil || !res.Freed {
			t.Fatalf("round %d: purge after the quarantine: %+v %v", round, res, err)
		}
		w.put(t, ctx, "sponsor", FieldInput{Type: modulekit.SettingString})
		if _, ok, _ := modulekit.Ext[string](w.get(t, ctx, "p").Extensions, "sponsor"); ok {
			t.Fatalf("round %d: reused key resurrected the purged value", round)
		}
	}
}
