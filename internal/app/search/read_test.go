package search_test

import (
	"testing"

	"github.com/caelyreth/incipit/internal/app/search"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

func TestReadTaskIDsAreStructuralAndStableAcrossSnapshots(t *testing.T) {
	t.Parallel()
	src := "-- Buy milk\n-+ Ship Beta\n"
	codec := syntax.CodecFor(syntax.FormatIn)
	s1, err := codec.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	s2, err := codec.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}

	c1 := search.Read(s1.Root())
	c2 := search.Read(s2.Root())
	if len(c1.Tasks) != 2 || len(c2.Tasks) != 2 {
		t.Fatalf("tasks len = %d / %d, want 2", len(c1.Tasks), len(c2.Tasks))
	}
	for i := range c1.Tasks {
		if c1.Tasks[i] != c2.Tasks[i] {
			t.Fatalf("task[%d] mismatch across fresh snapshots: %+v vs %+v", i, c1.Tasks[i], c2.Tasks[i])
		}
		if c1.Tasks[i].ID == "" {
			t.Fatalf("task[%d] has empty ID", i)
		}
	}
	if c1.Tasks[0].ID == c1.Tasks[1].ID {
		t.Fatalf("distinct tasks collided on ID %q", c1.Tasks[0].ID)
	}
	if c1.Tasks[0].ID != "0.0.0.0" || c1.Tasks[1].ID != "0.0.0.1" {
		t.Fatalf("unexpected structural task IDs: %q, %q", c1.Tasks[0].ID, c1.Tasks[1].ID)
	}

	// Verify explicit FieldAnchor takes precedence over the structural path.
	list := s1.Root().Slot(0).Child(0)
	firstItem := list.Slot(0).Child(0)
	tx := s1.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.SetNode{
		ID:    firstItem.ID(),
		Kind:  firstItem.Kind(),
		Attrs: firstItem.Attrs().With(profile.FieldAnchor, doc.Text("milk-task")),
	}); err != nil {
		t.Fatal(err)
	}
	anchored, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	cAnchored := search.Read(anchored.Root())
	if len(cAnchored.Tasks) != 2 || cAnchored.Tasks[0].ID != "#milk-task" {
		t.Fatalf("anchored task ID = %+v, want #milk-task", cAnchored.Tasks)
	}
}
