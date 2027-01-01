// Package offers defines concrete UI offer surfaces, shapes, and generic
// offer groups above the pure editing vocabulary.
package offers

import "github.com/caelyreth/incipit/internal/editor/vocab"

// Concrete offer shapes.
const (
	// OfferToggles are commands each turning something on or off.
	OfferToggles vocab.OfferShape = iota + 1
	// OfferChoice is one of its commands, the one on, a menu of them all.
	OfferChoice
	// OfferActions are commands each doing something once.
	OfferActions
)

// Concrete host surfaces that draw offers.
const (
	// SurfaceTools is the bar standing over the selection.
	SurfaceTools vocab.Surface = 1 << iota
	// SurfaceDock is the writing dock under the page.
	SurfaceDock
	// SurfaceMenu is the page's menu, of what is under the pointer or
	// selected.
	SurfaceMenu
	// SurfaceMenuBar is the app's menu bar.
	SurfaceMenuBar
)

// SelectionOffers grow and shrink the selection, whatever the profile.
var SelectionOffers = vocab.OfferGroup{ID: "selection", Label: "offers.selection", Shape: OfferActions,
	Order: 40, In: SurfaceTools}
