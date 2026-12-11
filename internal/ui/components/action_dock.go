package components

import (
	"slices"
	"strconv"

	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/ekesti/etch/gfx/geom"
	"github.com/ekesti/etch/kit/focus"
	"github.com/ekesti/etch/kit/nav"
	"github.com/ekesti/etch/rt/motion"
	"github.com/ekesti/etch/sys/input"
	"github.com/ekesti/etch/ui"
)

type ActionGroup struct {
	Key     string
	Label   string
	Actions []func()
	// Render, when set, draws the group's actions with the current frame's
	// context so exiting groups can keep rendering while collapsing out.
	Render func(*ui.Ctx)
}

type ActionDock struct {
	Key     string
	Label   string
	Groups  []ActionGroup
	Room    float32
	Animate bool
	Joined  bool
	Bare    float32
	Move    bool
}

type actionDockSlot struct {
	key      string
	group    ActionGroup
	present  bool
	isNew    bool
	naturalW float32
	naturalH float32
}

type actionDockState struct {
	initialized bool
	lineW       float32
	wrapped     bool
	slots       []actionDockSlot
}

func actionGroupKey(g ActionGroup, index int) string {
	if g.Key != "" {
		return g.Key
	}
	if g.Label != "" {
		return g.Label
	}
	return "#" + strconv.Itoa(index)
}

func (s *actionDockState) indexOfKey(key string) int {
	for i := range s.slots {
		if s.slots[i].key == key {
			return i
		}
	}
	return -1
}

func (s *actionDockState) sync(groups []ActionGroup, animate bool) {
	if !s.initialized || !animate {
		s.slots = s.slots[:0]
		for i, g := range groups {
			s.slots = append(s.slots, actionDockSlot{
				key:     actionGroupKey(g, i),
				group:   g,
				present: true,
			})
		}
		s.initialized = true
		return
	}

	inGroups := make(map[string]ActionGroup, len(groups))
	orderKeys := make([]string, len(groups))
	for i, g := range groups {
		k := actionGroupKey(g, i)
		orderKeys[i] = k
		inGroups[k] = g
	}

	existing := make(map[string]bool, len(s.slots))
	for i := range s.slots {
		k := s.slots[i].key
		existing[k] = true
		if g, ok := inGroups[k]; ok {
			s.slots[i].group = g
			s.slots[i].present = true
		} else {
			s.slots[i].present = false
		}
	}

	for i, g := range groups {
		k := orderKeys[i]
		if existing[k] {
			continue
		}
		existing[k] = true
		ns := actionDockSlot{
			key:     k,
			group:   g,
			present: true,
			isNew:   true,
		}
		insertAt := len(s.slots)
		for j := i + 1; j < len(orderKeys); j++ {
			if idx := s.indexOfKey(orderKeys[j]); idx >= 0 {
				insertAt = idx
				break
			}
		}
		s.slots = slices.Insert(s.slots, insertAt, ns)
	}
}

func (d ActionDock) View(c *ui.Ctx, semantic theme.Theme) ui.Handle {
	scale := UIFontSize(c)
	metrics := theme.DefaultControls.Scaled(scale)
	gap := theme.Space06.DIPs(scale)
	if d.Joined {
		gap = 0
	}
	room := theme.Space04.DIPs(scale)
	keeps := 1 - max(0, min(d.Bare, 1))
	pad := room * keeps

	var st *actionDockState
	var dock ui.Handle
	ui.Key(c, d.Key, func() {
		dockTick := ui.UseState(c, 0)
		_ = dockTick.Get(c)
		st = ui.Use(c, func() *actionDockState {
			return &actionDockState{}
		})
		st.wrapped = d.Room > 0 && st.lineW > d.Room
		st.sync(d.Groups, d.Animate)

		filtered := st.slots[:0]
		progresses := make([]float32, 0, len(st.slots))
		anyAnimating := false
		for i := range st.slots {
			slot := st.slots[i]
			p := float32(1)
			if d.Animate {
				ui.Key(c, "slot-anim-"+slot.key, func() {
					seeded := ui.Use(c, func() *bool { return new(bool) })
					target := float32(0)
					if slot.present {
						target = 1
					}
					if slot.isNew {
						if !*seeded {
							*seeded = true
							ui.AnimateFloat(c, 0, motion.SpringSpec{Instant: true})
							p = 0
							dockTick.Set(dockTick.Peek() + 1)
							return
						}
						if slot.naturalW <= 0 {
							p = ui.AnimateFloat(c, 0, motion.SpringSpec{Instant: true})
							return
						}
						slot.isNew = false
					}
					p = ui.AnimateFloat(c, target, Settle(MotionScene))
				})
			} else if !slot.present {
				p = 0
			}
			if !slot.present && p <= 0.002 {
				continue
			}
			if !slot.present || slot.isNew || p < 0.999 || p > 1.001 {
				anyAnimating = true
			}
			filtered = append(filtered, slot)
			progresses = append(progresses, p)
		}
		st.slots = filtered

		divW := 2*gap + 1
		dock = nav.Toolbar(c, nav.ToolbarOpts{
			Label:       d.Label,
			Orientation: focus.Horizontal,
		}, func(tb *nav.ToolbarScope) {
			ui.Provide(c, toolbarScopeKey, tb, func() {
				for idx := range st.slots {
					index := idx
					progress := progresses[index]
					if index > 0 {
						divP := min(progresses[index-1], progress)
						ui.Key(c, "div-"+st.slots[index].key, func() {
							if divP >= 0.999 {
								ui.Row(c).
									Shrink(0).
									PadXY(gap, 0).
									Align(ui.AlignCenter, ui.AlignCenter).
									Body(func() {
										VerticalDivider(c, semantic)
									})
							} else if divP > 0.002 {
								clamped := max(float32(0), min(divP, 1))
								ui.Row(c).
									Shrink(0).
									W(ui.Px(max(0, divW*clamped))).
									Clip(ui.ClipRect).
									Align(ui.AlignCenter, ui.AlignCenter).
									Opacity(clamped).
									Body(func() {
										VerticalDivider(c, semantic)
									})
							}
						})
					}

					slot := &st.slots[index]
					label := slot.group.Label
					if label == "" {
						label = d.Label
					}
					renderActions := func(ctx *ui.Ctx, present bool, g ActionGroup) {
						if g.Render != nil {
							g.Render(ctx)
							return
						}
						if !present {
							return
						}
						for _, action := range g.Actions {
							action()
						}
					}

					ui.Key(c, slot.key, func() {
						measuring := slot.isNew && slot.naturalW <= 0 && d.Animate
						exiting := !slot.present
						atRest := slot.present && !measuring && progress >= 0.999 && progress <= 1.001

						outer := ui.Row(c).
							Shrink(0).
							Align(ui.AlignStart, ui.AlignCenter)
						if exiting {
							outer = outer.PassThrough()
						}
						switch {
						case measuring:
							outer = outer.W(ui.Px(0)).H(ui.Px(metrics.Height)).Clip(ui.ClipRect)
						case !atRest && slot.naturalW > 0:
							outer = outer.
								W(ui.Px(max(0, slot.naturalW*progress))).
								H(ui.Px(max(slot.naturalH, metrics.Height))).
								Clip(ui.ClipRect)
						}

						outer.Body(func() {
							innerWrap := ui.Row(c).
								Shrink(0).
								Align(ui.AlignStart, ui.AlignCenter)
							if exiting || measuring {
								innerWrap = innerWrap.PassThrough()
							}
							switch {
							case measuring:
								probeW := max(d.Room, 1200)
								innerWrap = innerWrap.Float().Pos(0, 0).W(ui.Px(probeW)).Opacity(0)
							case !atRest:
								clamped := max(float32(0), min(progress, 1))
								if slot.naturalW > 0 {
									innerWrap = innerWrap.W(ui.Px(slot.naturalW))
								}
								innerWrap = innerWrap.Opacity(clamped).Scale(0.8 + 0.2*clamped)
							}

							innerWrap.Body(func() {
								renderContent := func() {
									contentRow := ui.Row(c).
										Access(ui.Access{Role: input.RoleGroup, Label: label}).
										Align(ui.AlignStart, ui.AlignCenter).
										Gap(theme.Space02.DIPs(scale))
									if slot.present {
										contentRow = contentRow.OnLayout(func(b, _ geom.RectF) {
											if b.W > 0 {
												slot.naturalW = float32(b.W)
												slot.naturalH = float32(b.H)
												if measuring {
													dockTick.Set(dockTick.Peek() + 1)
												}
											}
										})
									}
									contentRow.Body(func() {
										renderActions(c, slot.present, slot.group)
									})
								}
								if exiting || measuring {
									// Keep exiting and off-flow probe buttons out of roving toolbar focus.
									ui.Provide(c, toolbarScopeKey, nil, renderContent)
									return
								}
								renderContent()
							})
						})
					})
				}
			})
		}).
			Align(ui.AlignStart, ui.AlignCenter).
			Clip(ui.ClipRounded).
			PadAll(pad).
			Radius(metrics.DockRadius-(room-pad)).
			Border(ui.Border{Width: keeps, Color: semantic.Border.Variant.ScaleAlpha(keeps)}).
			Bg(semantic.Surface.Panel).
			OnLayout(func(bounds, _ geom.RectF) {
				if !st.wrapped && !anyAnimating && bounds.W > 0 {
					st.lineW = float32(bounds.W)
				}
			})
	})

	if st.wrapped {
		dock = dock.MaxW(ui.Pct(1))
	}
	return dock
}
