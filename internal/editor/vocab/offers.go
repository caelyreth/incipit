package vocab

// OfferShape is an opaque UI offer group presentation shape.
type OfferShape uint8

// Surface is an opaque bitset of host surfaces where an offer group appears.
type Surface uint8

// OfferGroup names a group of offered commands and which host surfaces draw it.
type OfferGroup struct {
	ID    string
	Label string
	Shape OfferShape
	Key   string
	Order int
	In    Surface
}
