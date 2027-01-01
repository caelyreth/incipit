package shell

import (
	"runtime"

	"ekesti.dev/etch/kit/focus"
	"ekesti.dev/etch/kit/overlay"
	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/ui"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

// FocusWithin reports whether the keyboard focus is anywhere in the shell,
// what floats over it among it: a press on what takes no focus, as a
// pane's background, leaves it nowhere.
func (s *State) FocusWithin(c *ui.Ctx) bool {
	return s.rootRef.FocusWithin(c)
}

// Typing reports whether a field of the shell is open for typing, or about
// to take the focus as it opens: a sheet's find, the pill on the field, or
// a group's name being written.
func (s *State) Typing() bool {
	return s.FindRequested || s.finder.open || s.desk.switcher.open || !s.OnDesk() || s.field.renaming != ""
}

// View draws the field and the desk where the window looks (scene.go),
// and the writing actions floating over them.
func (s *State) View(c *ui.Ctx) {
	_ = s.revState().Get(c)
	relayout := s.field.relayoutDirty
	s.field.relayoutDirty = false
	if !relayout {
		s.field.resizing = false
	}
	now := s.Colors.FrameNow(c)
	s.syncClock(c, now)
	semantic, changing := s.Colors.At(s.Settings, now)
	if changing {
		c.RequestFrame()
	}
	followWait := s.follow(now)
	w, h := viewportSize(c)
	layout := theme.DefaultLayout
	rootRef := ui.Use[ui.Ref](c)
	root := ui.Box(c).Ref(rootRef).Fill().Bg(semantic.Surface.Background).
		OnKeyDown(func(ev *ui.InputEvent) {
			if s.OnDesk() {
				if matchesShortcut(ev, 0, input.KeyEscape) {
					if s.deskEscape(s.frameNow(c)) {
						s.markDirty()
						ev.StopPropagation()
					}
				}
				return
			}
			if c.FocusTakesText() {
				return
			}
			switch {
			case matchesShortcut(ev, 0, input.KeyEscape):
				s.escapeField()
				s.markDirty()
				ev.StopPropagation()
			case !s.InSettings() && matchesShortcut(ev, primaryMod(), input.KeyZ):
				s.Undo()
				s.markDirty()
				ev.StopPropagation()
			case !s.InSettings() && (matchesShortcut(ev, primaryMod()|input.ModShift, input.KeyZ) || (runtime.GOOS != "darwin" && matchesShortcut(ev, primaryMod(), input.KeyY))):
				s.Redo()
				s.markDirty()
				ev.StopPropagation()
			case s.field.acting && matchesShortcut(ev, 0, input.KeyUp):
				s.actionKey(input.KeyUp)
				s.markDirty()
				ev.StopPropagation()
			case s.field.acting && matchesShortcut(ev, 0, input.KeyDown):
				s.actionKey(input.KeyDown)
				s.markDirty()
				ev.StopPropagation()
			case s.field.acting && matchesShortcut(ev, 0, input.KeyEnter):
				s.actionKey(input.KeyEnter)
				s.markDirty()
				ev.StopPropagation()
			}
		})
	s.rootRef = rootRef
	animate := s.animate(c)
	s.field.drag = activeShellDrag(c)
	s.keepDesk()
	viewCh, at, settled := s.viewSpring(c, root, w, animate)
	viewClamped := viewCh.Clamp(c, 0, 1)
	flying := !settled
	hidden := s.OnDesk() && settled
	root.Body(func() {
		overlay.ProvideTooltipGroup(c, focus.HoverDelayOpts{OpenDelay: theme.TooltipDelay}, func() {
			ui.WithFg(c, semantic.Text.Default, func() {
				components.ProvideHints(c, semantic, func() {
					components.Menus(c, semantic, s.Settings.DrawnMenus, func() {
					room := fieldRoom{w - 2*s.laneRoom(), h, s.Settings.UIFontSize}
					resized := !hidden && (room != s.field.room || s.field.resizing)
					if resized {
						s.field.resizing = true
					}
					fieldAnimate := animate && !s.field.hidden && !resized && settled
					fieldLook := stageLook{Scale: 1, Shown: 1}
					fieldStage := ui.Box(c).Absolute().Pos(0, 0).Size(ui.Px(w), ui.Px(h)).PassThrough()
					if s.OnDesk() || flying {
						fieldStage = fieldStage.PassThroughSubtree()
					}
					if s.OnDesk() {
						fieldStage = fieldStage.Disabled(true)
					}
					if flying {
						fieldStage.Bind().TranslateX(ui.Lerp(c, 0, -aside.Shift*w, viewClamped))
					} else if !hidden && at > 0.001 {
						fieldStage = fieldStage.TranslateX(-at * aside.Shift * w)
					}
					type fieldLaneMemoKey struct {
						liveGen    uint64
						libRev     uint64
						w, h       float32
						hidden     bool
						animate    bool
						semantic   theme.Theme
						fontSize   float32
						titleBar   ui.TitleBar
						inTrash    bool
						inSettings bool
						listed     bool
						query      string
						renaming   string
						dragActive bool
						railCount  int
						scroll     float32
						keptTop    float32
						a11y       bool
					}
					type laneMemoKey struct {
						liveGen    uint64
						libRev     uint64
						heldRev    uint64
						heldCount  int
						w, h       float32
						hidden     bool
						animate    bool
						semantic   theme.Theme
						fontSize   float32
						dragActive bool
						preview    stageRect
						a11y       bool
					}
					var libRev uint64
					if s.Library != nil {
						libRev = s.Library.Revision()
					}
					fieldStage.Body(func() {
						ui.Key(c, "field-scope", func() {
							ui.Scope(c, func(c *ui.Ctx) {
								s.fieldView(c, semantic, fieldLook, s.laneRoom(), w-2*s.laneRoom(), h, hidden, fieldAnimate)
							})
						})
						ui.Key(c, "field-lane-scope", func() {
							flGen := ui.Use[uint64](c)
							flKey := fieldLaneMemoKey{
								libRev:     libRev,
								w:          w,
								h:          h,
								hidden:     hidden,
								animate:    fieldAnimate,
								semantic:   semantic,
								fontSize:   s.Settings.UIFontSize,
								titleBar:   c.Env().TitleBar,
								inTrash:    s.inTrash(),
								inSettings: s.InSettings(),
								listed:     s.field.listed,
								query:      s.FieldQuery(),
								renaming:   s.field.renaming,
								dragActive: s.field.drag != nil,
								railCount:  len(s.field.rail),
								keptTop:    s.field.kept.top,
								a11y:       c.Env().AccessibilityOn,
							}
							if s.field.listed {
								flKey.scroll = s.field.scroll
							}
							for _, r := range s.field.keptRows {
								if r.leaving {
									*flGen++
									flKey.liveGen = *flGen
									break
								}
							}
							ui.Memo(c, flKey, func(c *ui.Ctx, _ fieldLaneMemoKey) {
								s.fieldLaneView(c, semantic, fieldLook, w, h, hidden, fieldAnimate)
							})
						})
					})
					ui.Key(c, "lane-scope", func() {
						lnKey := laneMemoKey{
							libRev:     libRev,
							heldRev:    s.lane.heldRev,
							heldCount:  len(s.lane.held),
							w:          w,
							h:          h,
							hidden:     hidden,
							animate:    fieldAnimate,
							semantic:   semantic,
							fontSize:   s.Settings.UIFontSize,
							dragActive: s.field.drag != nil,
							preview:    s.lane.preview,
							a11y:       c.Env().AccessibilityOn,
						}
						ui.Memo(c, lnKey, func(c *ui.Ctx, _ laneMemoKey) {
							s.laneView(c, semantic, w, h, hidden, fieldAnimate)
						})
					})
					rest := s.deskRest(w, h)
					scene := buildStage(w, h, at, rest, aside)
					if !hidden && (flying || at > 0.001) {
						// The field darkens behind the desk coming up: a veil over it,
						// so the field is not painted anew each frame of the way.
						ui.Key(c, "veil", func() {
							veil := ui.Box(c).Absolute().Pos(0, 0).Size(ui.Px(w), ui.Px(h)).PassThrough().
								Bg(semantic.Surface.Background)
							if flying {
								veil.Bind().Opacity(ui.Lerp(c, 0, aside.Dim, viewClamped))
							} else {
								veil.Opacity(1 - scene.Field.Shown)
							}
						})
					}
					ui.Key(c, "desk-view", func() {
						ui.Scope(c, func(c *ui.Ctx) {
							s.deskView(c, semantic, layout, scene, rest, viewClamped, settled, w, h, animate)
						})
					})
					components.Floating(c, func() {
						if len(s.desk.columns) > 0 && (s.OnDesk() || flying || at > 0.5) {
							ui.Key(c, "dock", func() {
								s.dock(c, semantic, viewClamped, flying)
							})
						}
					})
					s.infoView(c, semantic, animate)
					s.viewContextMenu(c, semantic)
				})
				})
			})
		})
		if followWait > 0 {
			c.WakeAfter(followWait)
		}
	})
	s.textFocused = c.FocusTakesText()
}
