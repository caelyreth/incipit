package vocab

import "testing"

func TestCapabilitySetOperationsAndPresets(t *testing.T) {
	t.Parallel()

	// Disjointness of base, .in-only, and .md-compat groups.
	if CapBase&CapInOnly != 0 {
		t.Fatalf("CapBase overlaps CapInOnly: %b", CapBase&CapInOnly)
	}
	if CapBase&CapMDCompat != 0 {
		t.Fatalf("CapBase overlaps CapMDCompat: %b", CapBase&CapMDCompat)
	}
	if CapInOnly&CapMDCompat != 0 {
		t.Fatalf("CapInOnly overlaps CapMDCompat: %b", CapInOnly&CapMDCompat)
	}

	// Preset membership.
	if !CapsIn.Has(CapBase) || !CapsIn.Has(CapInOnly) || CapsIn.HasAny(CapMDCompat) {
		t.Fatalf("CapsIn preset mismatch: %b", CapsIn)
	}
	if !CapsMarkdown.Has(CapBase) || !CapsMarkdown.Has(CapMDCompat) || CapsMarkdown.HasAny(CapInOnly) {
		t.Fatalf("CapsMarkdown preset mismatch: %b", CapsMarkdown)
	}
	if !CapsAll.Has(CapsIn) || !CapsAll.Has(CapsMarkdown) {
		t.Fatalf("CapsAll must cover both CapsIn and CapsMarkdown")
	}

	// Has / HasAny / With / Without.
	if !CapabilitySet(0).Has(0) {
		t.Fatal("Has(0) must be true")
	}
	if CapsIn.Has(CapMeta | CapOpaqueHTML) {
		t.Fatal("CapsIn must not satisfy combined CapMeta|CapOpaqueHTML")
	}
	if !CapsIn.HasAny(CapMeta | CapOpaqueHTML) {
		t.Fatal("CapsIn must satisfy HasAny(CapMeta|CapOpaqueHTML)")
	}
	ext := CapsMarkdown.With(CapMathTypst)
	if !ext.Has(CapMathTypst) || !ext.Has(CapOpaqueHTML) {
		t.Fatal("With did not set bit cleanly")
	}
	if ext.Without(CapMathTypst) != CapsMarkdown {
		t.Fatal("Without did not restore original CapabilitySet")
	}
}
