package components

import (
	"time"

	"ekesti.dev/etch/kit/focus"
	"ekesti.dev/etch/kit/overlay"
	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/ui"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

// HintSide is where a hint stands by its control: toward the open space
// beside it, so it never covers a neighbour.
type HintSide uint8

const (
	// HintAbove stands over the control, centred, or under it where there
	// is no room above.
	HintAbove HintSide = iota
	// HintBelow stands under it, as for what stands on the title line.
	HintBelow
	// HintAfter stands past its trailing edge, as for the field lane's.
	HintAfter
	// HintBefore stands before its leading edge, as for the desk lane's.
	HintBefore
)

type hintHost struct {
	rev         ui.State[uint64]
	grp         *focus.HoverDelayGroup
	nowFn       func() time.Duration
	active      *hintTriggerSlot
	open        bool
	deadline    time.Duration
	hasDeadline bool
}

var hintHostKey = ui.NewEnvKey[*hintHost](nil)

func (h *hintHost) now() time.Duration {
	if h != nil && h.nowFn != nil {
		return h.nowFn()
	}
	return 0
}

func (h *hintHost) activate(slot *hintTriggerSlot, immediate bool) {
	if h == nil || slot == nil {
		return
	}
	now := h.now()
	delay := theme.TooltipDelay
	if immediate {
		delay = 0
	} else if h.grp != nil {
		delay = h.grp.EffectiveOpenDelay(now)
	}
	if h.active != nil && h.active != slot && h.open && h.grp != nil {
		h.grp.Deactivate(h.active.groupID, now)
	}
	h.active = slot
	if delay <= 0 {
		h.open = true
		h.hasDeadline = false
		if h.grp != nil {
			h.grp.Activate(slot.groupID)
		}
	} else {
		h.open = false
		h.deadline = now + delay
		h.hasDeadline = true
	}
	h.rev.Touch()
}

func (h *hintHost) deactivate(slot *hintTriggerSlot) {
	if h == nil || h.active != slot {
		return
	}
	if h.open && h.grp != nil {
		h.grp.Deactivate(slot.groupID, h.now())
	}
	h.open = false
	h.hasDeadline = false
	h.active = nil
	h.rev.Touch()
}

type hintTriggerSlot struct {
	host    *hintHost
	ref     ui.Ref
	groupID uint64
	label   string
	binding string
	side    HintSide
	onHover func(bool)
	onFocus func(bool)
	onBlur  func()
	onDown  func(*ui.InputEvent)
}

func (s *hintTriggerSlot) init(host *hintHost) {
	s.host = host
	if s.onHover == nil {
		s.onHover = func(entered bool) {
			if s.host == nil {
				return
			}
			if entered {
				s.host.activate(s, false)
			} else {
				s.host.deactivate(s)
			}
		}
		s.onFocus = func(byKey bool) {
			if s.host != nil && byKey {
				s.host.activate(s, true)
			}
		}
		s.onBlur = func() {
			if s.host != nil {
				s.host.deactivate(s)
			}
		}
		s.onDown = func(*ui.InputEvent) {
			if s.host != nil {
				s.host.deactivate(s)
			}
		}
	}
	if host != nil && host.grp != nil && s.groupID == 0 {
		s.groupID = host.grp.AllocID()
	}
}

func (s *hintTriggerSlot) Dispose() {
	if s.host != nil && s.host.active == s {
		s.host.deactivate(s)
	}
}

func hintAnchor(side HintSide, gap float32) ui.AnchorOpts {
	switch side {
	case HintBelow:
		return ui.AnchorOpts{Side: ui.AnchorBottom, Align: ui.AnchorCenter, Offset: gap, Margin: 6}
	case HintAfter:
		return ui.AnchorOpts{Side: ui.AnchorRight, Align: ui.AnchorCenter, Offset: gap, Margin: 6}
	case HintBefore:
		return ui.AnchorOpts{Side: ui.AnchorLeft, Align: ui.AnchorCenter, Offset: gap, Margin: 6}
	default:
		return ui.AnchorOpts{Side: ui.AnchorTop, Align: ui.AnchorCenter, Offset: gap, Margin: 6}
	}
}

// ProvideHints mounts a single shared tooltip overlay host for all descendant
// Hint calls, avoiding per-control tooltip scopes, portals, and transitions
// on every rebuild while preserving delayed hover and keyboard-focus hints.
func ProvideHints(c *ui.Ctx, semantic theme.Theme, body func()) {
	if body == nil {
		return
	}
	host := ui.Use[hintHost](c)
	host.grp = overlay.TooltipGroup.Get(c)
	host.nowFn = c.Now
	ui.Provide(c, hintHostKey, host, func() {
		body()
		ui.Key(c, "hint-host", func() {
			ui.Scope(c, func(c *ui.Ctx) {
				_ = host.rev.Get(c)
				if host.hasDeadline && !host.open && host.active != nil {
					now := c.Now()
					if now >= host.deadline {
						host.open = true
						host.hasDeadline = false
						if host.grp != nil {
							host.grp.Activate(host.active.groupID)
						}
					} else {
						c.WakeAfter(host.deadline - now)
					}
				}
				slot := host.active
				if !host.open && slot == nil {
					return
				}
				scale := UIFontSize(c)
				k := scale / theme.DefaultUIFontSize
				gap := 6 * k
				animate := !ReducedMotion(c) && MotionEnabled(c, true)
				spec := ui.PresenceSpec{
					Enter: Settle(MotionQuick),
					Exit:  Settle(MotionQuick),
					From:  ui.PresenceVisual{}.Opacity(0),
				}
				if !animate {
					snap := ui.SpringSpec{Instant: true}
					spec.Enter, spec.Exit = snap, snap
				}
				var targetRef *ui.Ref
				var side HintSide
				var label, binding string
				if slot != nil {
					targetRef = &slot.ref
					side = slot.side
					label = slot.label
					binding = slot.binding
				}
				ui.Presence(c, host.open && slot != nil, spec, func(c *ui.Ctx, ps ui.PresenceState) {
					if label == "" {
						return
					}
					tip := ui.Box(c).
						PassThroughSubtree().
						Portal(ui.PortalOpts{
							ZOrder:    250,
							AnchorRef: targetRef,
							Anchor:    hintAnchor(side, gap),
						}).
						Access(ui.Access{Role: input.RoleTooltip, Label: label}).
						Apply(RaisedSurface(semantic, scale)).
						PadXY(8*k, 4*k).
						Radius(8 * k).
						Border(ui.Border{Width: 1, Color: semantic.Border.Variant}).
						Shadow(ui.Shadow{OffsetY: 2 * k, Blur: 10 * k, Color: ui.RGBA(0, 0, 0, 0.14)})
					tip.Bind().Opacity(ps.Progress).Body(func() {
						ui.Row(c).Align(ui.AlignStart, ui.AlignCenter).Gap(8 * k).Body(func() {
							CenteredLabel(c, label, theme.TextSmall, semantic.Text.Default)
							if binding != "" {
								CenteredLabel(c, binding, theme.TextSmall, semantic.Text.Muted)
							}
						})
					})
				})
			})
		})
	})
}

// Hint attaches a delayed hover/focus tooltip in the shell's raised hairline
// material to el without disturbing focus or layout. When a ProvideHints host
// is active, Hint reuses the shared tooltip portal with zero per-rebuild
// overlay allocations; otherwise it falls back to overlay.AttachTooltip.
func Hint(c *ui.Ctx, semantic theme.Theme, el ui.Node, label, binding string, side HintSide) ui.Node {
	if label == "" || c == nil || el.Key() == 0 {
		return el
	}
	if host := hintHostKey.Get(c); host != nil {
		var slot *hintTriggerSlot
		ui.Key(c, uint64(el.Key())^0x517cc1b727220a95, func() {
			slot = ui.Use[hintTriggerSlot](c)
		})
		slot.init(host)
		slot.label = label
		slot.binding = binding
		slot.side = side
		return el.Ref(&slot.ref).
			OnHover(slot.onHover).
			OnFocus(slot.onFocus).
			OnBlur(slot.onBlur).
			OnPointerDown(slot.onDown)
	}
	scale := UIFontSize(c)
	k := scale / theme.DefaultUIFontSize
	gap := 6 * k
	anchor := hintAnchor(side, gap)
	animate := !ReducedMotion(c) && MotionEnabled(c, true)

	return overlay.AttachTooltip(c, el,
		func(c *ui.Ctx, h ui.Node, st overlay.OverlayState) {
			h.Apply(RaisedSurface(semantic, scale)).
				PadXY(8*k, 4*k).
				Radius(8 * k).
				Border(ui.Border{Width: 1, Color: semantic.Border.Variant}).
				Shadow(ui.Shadow{OffsetY: 2 * k, Blur: 10 * k, Color: ui.RGBA(0, 0, 0, 0.14)}).
				Bind().Opacity(st.Progress).Body(func() {
				ui.Row(c).Align(ui.AlignStart, ui.AlignCenter).Gap(8 * k).Body(func() {
					CenteredLabel(c, label, theme.TextSmall, semantic.Text.Default)
					if binding != "" {
						CenteredLabel(c, binding, theme.TextSmall, semantic.Text.Muted)
					}
				})
			})
		},
		overlay.TooltipOpts{
			OpenDelay:    theme.TooltipDelay,
			HasOpenDelay: true,
			Anchor:       anchor,
			Label:        label,
			Transition:   PopoverTransition(scale, animate),
		},
	)
}
