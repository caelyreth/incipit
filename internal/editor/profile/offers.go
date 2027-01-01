package profile

import (
	"github.com/caelyreth/incipit/internal/editor/offers"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// The profile's offer groups (vocab.OfferGroup), which its policies put
// their commands forward in; the selection's own are offers'
// (offers.SelectionOffers).
var (
	// LookUpOffers look up what the text selected, or the word at the
	// caret, means: first in the page's menu, as the system's are.
	LookUpOffers = vocab.OfferGroup{ID: "lookUp", Label: "offers.lookUp", Shape: offers.OfferActions,
		Order: 1, In: offers.SurfaceMenu}
	// SpellingOffers learn or ignore the misspelled word at the caret,
	// after Look Up, as the system's are.
	SpellingOffers = vocab.OfferGroup{ID: "spelling", Label: "offers.spelling", Shape: offers.OfferActions,
		Order: 2, In: offers.SurfaceMenu}
	// InsertOffers are what is inserted at the selection.
	InsertOffers = vocab.OfferGroup{ID: "insert", Label: "offers.insert", Shape: offers.OfferActions,
		Order: 10, In: offers.SurfaceDock | offers.SurfaceMenuBar}
	// KindOffers are the kinds the blocks selected turn into.
	KindOffers = vocab.OfferGroup{ID: "kind", Label: "offers.kind", Shape: offers.OfferChoice, Key: "t",
		Order: 20, In: offers.SurfaceTools | offers.SurfaceDock | offers.SurfaceMenuBar}
	// MoveOffers move the caret's block past its neighbour, in the menu
	// bar beside their keys.
	MoveOffers = vocab.OfferGroup{ID: "move", Label: "offers.move", Shape: offers.OfferActions,
		Order: 25, In: offers.SurfaceMenuBar}
	// MarkOffers are the marks of the text selected.
	MarkOffers = vocab.OfferGroup{ID: "marks", Label: "offers.marks", Shape: offers.OfferToggles,
		Order: 30, In: offers.SurfaceTools | offers.SurfaceDock | offers.SurfaceMenuBar}
	// PictureOffers use a figure's picture, PictureReplaceOffers replace
	// it, and PictureAlignOffers set it in the page.
	PictureOffers = vocab.OfferGroup{ID: "picture", Label: "offers.picture", Shape: offers.OfferActions,
		Order: 50, In: offers.SurfaceMenu}
	PictureReplaceOffers = vocab.OfferGroup{ID: "picture.replace", Label: "offers.picture", Shape: offers.OfferActions,
		Order: 51, In: offers.SurfaceMenu}
	PictureAlignOffers = vocab.OfferGroup{ID: "picture.align", Label: "offers.pictureAlign", Shape: offers.OfferActions,
		Order: 52, In: offers.SurfaceMenu}
	// TableLineOffers add a table's rows and columns, TableFormatOffers
	// set their alignment and header, and TableRemoveOffers remove them or
	// the table.
	TableLineOffers = vocab.OfferGroup{ID: "table.lines", Label: "offers.tableLines", Shape: offers.OfferActions,
		Order: 60, In: offers.SurfaceMenu}
	TableFormatOffers = vocab.OfferGroup{ID: "table.format", Label: "offers.tableFormat", Shape: offers.OfferActions,
		Order: 61, In: offers.SurfaceMenu}
	TableRemoveOffers = vocab.OfferGroup{ID: "table.remove", Label: "offers.tableRemove", Shape: offers.OfferActions,
		Order: 62, In: offers.SurfaceMenu}
	// FormulaOffers change a formula's notation.
	FormulaOffers = vocab.OfferGroup{ID: "formula", Label: "offers.formula", Shape: offers.OfferActions,
		Order: 70, In: offers.SurfaceMenu}
)
