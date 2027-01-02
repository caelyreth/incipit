package storage

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/app/workspace"
)

func TestLayoutEqualComparesByValue(t *testing.T) {
	t.Parallel()
	layout := func() Layout {
		return Layout{Columns: []Column{{Page: 1}, {Page: 2, Scroll: 4}}, Front: 1, HasFront: true, Scroll: map[PageKey]float32{1: 12}}
	}
	changed := []func(*Layout){
		func(l *Layout) { l.Columns[0].Page = 3 },
		func(l *Layout) { l.Columns[1].View.NodePath = []int{0, 0, 3} },
		func(l *Layout) { l.Front = 0 },
		func(l *Layout) { l.HasFront = false },
		func(l *Layout) { l.Scroll[1] = 13 },
	}
	if !layout().Equal(layout()) {
		t.Fatal("separately allocated layouts differ")
	}
	for index, change := range changed {
		other := layout()
		change(&other)
		if layout().Equal(other) || other.Equal(layout()) {
			t.Fatalf("change %d went unnoticed", index)
		}
	}
}

func TestSaverOwnsQueuedLayoutAndLibrary(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	saver := store.Autosave()
	saver.Page(1, Summary{Title: "one"})

	layout := Layout{
		Columns:  []Column{{Page: 1}},
		HasFront: true,
		Scroll:   map[PageKey]float32{1: 12},
	}
	records := library.Records{
		Groups: []library.GroupRecord{{
			Group:    library.Group{ID: 2, Name: "Original"},
			Position: 1,
		}},
		Sheets: []library.SheetRecord{{
			Sheet:    library.Sheet{ID: 1, Group: 2},
			Position: 2,
		}},
	}
	saver.Layout(layout)
	saver.Library(records)

	// These are the caller's values once the calls return.
	layout.Columns[0].Page = 9
	layout.Scroll[1] = 99
	records.Groups[0].Name = "Changed"
	records.Sheets[0].Group = 9

	if err := saver.Flush(); err != nil {
		t.Fatal(err)
	}
	notebook, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	stored := notebook.Layout
	if !slices.EqualFunc(stored.Columns, []Column{{Page: 1}}, Column.equal) || !stored.HasFront || stored.Scroll[1] != 12 {
		t.Fatalf("layout after caller mutation = %+v", stored)
	}
	if len(notebook.Library.Groups) != 1 || notebook.Library.Groups[0].Name != "Original" {
		t.Fatalf("groups after caller mutation = %+v", notebook.Library.Groups)
	}
	if len(notebook.Library.Sheets) != 1 || notebook.Library.Sheets[0].Group != 2 {
		t.Fatalf("sheets after caller mutation = %+v", notebook.Library.Sheets)
	}
	if err := saver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSaverOwnsConcurrentLayoutSnapshots(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	saver := store.Autosave()

	stopFlushing := make(chan struct{})
	flushesDone := make(chan struct{})
	var flushErr error
	go func() {
		defer close(flushesDone)
		for {
			select {
			case <-stopFlushing:
				return
			default:
			}
			if err := saver.Flush(); err != nil {
				flushErr = err
				return
			}
		}
	}()

	var enqueued sync.WaitGroup
	for index := 1; index <= 32; index++ {
		enqueued.Add(1)
		go func(key PageKey) {
			defer enqueued.Done()
			layout := Layout{
				Columns:  []Column{{Page: key, Scroll: float32(key)}},
				HasFront: true,
				Scroll:   map[PageKey]float32{key: float32(key)},
			}
			saver.Layout(layout)

			layout.Columns[0].Page = 0
			layout.Scroll[key] = 999
		}(PageKey(index))
	}
	enqueued.Wait()
	close(stopFlushing)
	<-flushesDone
	if flushErr != nil {
		t.Fatal(flushErr)
	}
	if err := saver.Flush(); err != nil {
		t.Fatal(err)
	}

	notebook, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	layout := notebook.Layout
	if !layout.HasFront || len(layout.Columns) != 1 {
		t.Fatalf("incoherent saved layout = %+v", layout)
	}
	key := layout.Columns[0].Page
	if layout.Scroll[key] != float32(key) || layout.Columns[0].Scroll != float32(key) {
		t.Fatalf("saved scroll = %v for page %d", layout.Scroll[key], key)
	}
	if err := saver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLayoutJSONCompatibilityWithWorkspaceViewState(t *testing.T) {
	t.Parallel()
	raw := `{
		"columns": [{
			"page": 7,
			"scroll": 42.5,
			"view": {
				"kind": 0,
				"anchor": {"blockPath": [0, 0, 2], "anchor": "sec-a", "slot": 0, "offset": 3, "stop": 1},
				"head": {"blockPath": [0, 0, 2], "anchor": "sec-a", "slot": 0, "offset": 9, "stop": 0}
			}
		}],
		"front": 0,
		"hasFront": true,
		"scroll": {"7": 42.5},
		"views": {
			"8": {
				"kind": 1,
				"anchor": {"slot": 0, "offset": 0, "stop": 0},
				"head": {"slot": 0, "offset": 0, "stop": 0},
				"nodePath": [0, 0, 4],
				"nodeAnchor": "fig-1"
			}
		}
	}`
	var decoded Layout
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("unmarshal legacy layout.json: %v", err)
	}
	want := Layout{
		Columns: []Column{{
			Page:   7,
			Scroll: 42.5,
			View: workspace.ViewState{
				Kind:   workspace.SelectText,
				Anchor: workspace.Caret{BlockPath: []int{0, 0, 2}, Anchor: "sec-a", Slot: 0, Offset: 3, Stop: 1},
				Head:   workspace.Caret{BlockPath: []int{0, 0, 2}, Anchor: "sec-a", Slot: 0, Offset: 9, Stop: 0},
			},
		}},
		Front:    0,
		HasFront: true,
		Scroll:   map[PageKey]float32{7: 42.5},
		Views: map[PageKey]workspace.ViewState{
			8: {
				Kind:       workspace.SelectNode,
				NodePath:   []int{0, 0, 4},
				NodeAnchor: "fig-1",
			},
		},
	}
	if !decoded.Equal(want) {
		t.Fatalf("decoded layout = %+v, want %+v", decoded, want)
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal layout: %v", err)
	}
	var roundTrip Layout
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatalf("unmarshal round-trip: %v", err)
	}
	if !roundTrip.Equal(want) {
		t.Fatalf("round-trip layout = %+v, want %+v", roundTrip, want)
	}
}
