package settings

import (
	"cmp"
	"slices"
	"strings"

	"github.com/caelyreth/incipit/internal/app/fonts"
	appsettings "github.com/caelyreth/incipit/internal/app/settings"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/caelyreth/incipit/locales"
	"github.com/egoist/mygo/ui"
)

type fontSlot uint8

const (
	fontSlotNone fontSlot = iota
	fontSlotLatin
	fontSlotCJK
	fontSlotCode
)

type fontPickerState struct {
	slot    fontSlot
	wasSlot fontSlot
	query   string
	active  int
	scroll  ui.ScrollState
}

type fontPickerItem struct {
	key      string
	family   string // "" follows the slot's default/preset
	label    string
	note     string
	badge    string
	selected bool
}

type fontSlotSpec struct {
	slot        fontSlot
	key         string
	label       string
	description string
	current     string
	buttonLabel string
	defaultNote string
	kind        appsettings.AppearanceKind
	preferMono  bool
}

// typefacePreview draws a compact live specimen using the active Latin, CJK,
// and Code font stacks so each font choice gives immediate visual feedback.
func (s *State) typefacePreview(c *ui.Context, semantic theme.Theme) {
	scale := s.Theme.UIFontSize
	k := scale / theme.DefaultUIFontSize
	inset := theme.Space16.DIPs(scale)
	fams := s.previewFamilies()
	cjkFam := cmp.Or(fams.CJK, fams.Latin)
	ui.Column(c).Key("typeface-preview").WidthPercent(100).MinWidth(0).Children(func() {
		ui.Row(c).WidthPercent(100).MinWidth(0).Padding(theme.Space12.DIPs(scale), inset, theme.Space12.DIPs(scale), inset).
			Children(func() {
				ui.Column(c).WidthPercent(100).MinWidth(0).Padding(theme.Space12.DIPs(scale), theme.Space16.DIPs(scale)).
					Gap(theme.Space06.DIPs(scale)).
					Radius(theme.DefaultControls.Scaled(scale).Radius).
					Border(components.Rim, semantic.Border.Variant).
					Background(semantic.Surface.Inset).Children(func() {
					ui.Row(c).WidthPercent(100).AlignItems(ui.Baseline).Gap(theme.Space12.DIPs(scale)).Children(func() {
						ui.Text(c, "Ag").Font(fams.Latin).FontSize(22 * k).FontWeight(600).
							TextColor(semantic.Text.Heading).SingleLine().Shrink(0)
						ui.Text(c, locales.TypefaceSample()).Font(fams.Latin).FontSize(14 * k).
							TextColor(semantic.Text.Default).MinWidth(0).Grow(1)
					})
					ui.Row(c).WidthPercent(100).AlignItems(ui.Baseline).Gap(theme.Space12.DIPs(scale)).Children(func() {
						ui.Text(c, locales.TypefaceSampleCjk()).Font(cjkFam).FontSize(14 * k).
							TextColor(semantic.Text.Default).MinWidth(0).Grow(1)
					})
					ui.Row(c).WidthPercent(100).AlignItems(ui.Center).Children(func() {
						ui.Box(c).Padding(theme.Space02.DIPs(scale), theme.Space06.DIPs(scale)).
							Radius(theme.DefaultControls.Scaled(scale).InnerRadius).
							Background(semantic.Surface.Page).
							Border(components.Rim, semantic.Border.Variant).Children(func() {
							ui.Text(c, locales.TypefaceSampleCode()).Font(fams.Code).FontSize(12.5 * k).
								TextColor(semantic.Text.Muted).SingleLine()
						})
					})
				})
			})
		ui.Row(c).WidthPercent(100).PaddingStart(inset).Children(func() {
			components.HorizontalDivider(c, semantic, components.VariantDivider)
		})
	})
}

func (s *State) previewFamilies() fonts.Families {
	if s.Theme.Fonts.Latin != "" {
		return s.Theme.Fonts
	}
	values := s.Data.AppearanceValues
	return fonts.Resolve(values.Typeface, values.LatinFont, values.CJKFont, values.CodeFont, values.CJKForms, func(id string) bool {
		return slices.ContainsFunc(s.Fonts, func(r FontRow) bool { return r.Face.ID == id && r.Kept })
	})
}

func (s *State) closeFontPicker() {
	s.fontPicker.slot = fontSlotNone
	s.fontPicker.query = ""
}

func (s *State) fontSlotSpec(slot fontSlot) fontSlotSpec {
	values := s.Data.AppearanceValues
	styleFallback := values.Typeface.Generic()
	switch slot {
	case fontSlotCJK:
		presetFamily := ""
		if row := s.row(values.Typeface, values.CJKForms); row != nil && row.Kept {
			presetFamily = row.Face.Family
		}
		buttonLabel := cmp.Or(values.CJKFont, presetFamily, locales.SystemDefault())
		defaultNote := locales.SystemDefaultNote(styleFallback)
		if presetFamily != "" {
			defaultNote = locales.PresetDefaultNote(presetFamily)
		}
		return fontSlotSpec{
			slot:        fontSlotCJK,
			key:         "cjk-font-picker",
			label:       locales.CjkFont(),
			description: locales.CjkFontDescription(),
			current:     values.CJKFont,
			buttonLabel: buttonLabel,
			defaultNote: defaultNote,
			kind:        appsettings.SetCJKFont,
		}
	case fontSlotCode:
		return fontSlotSpec{
			slot:        fontSlotCode,
			key:         "code-font-picker",
			label:       locales.CodeFont(),
			description: locales.CodeFontDescription(),
			current:     values.CodeFont,
			buttonLabel: cmp.Or(values.CodeFont, locales.SystemDefault()),
			defaultNote: locales.SystemDefaultNote(theme.MonoFontFamily),
			kind:        appsettings.SetCodeFont,
			preferMono:  true,
		}
	default:
		return fontSlotSpec{
			slot:        fontSlotLatin,
			key:         "latin-font-picker",
			label:       locales.LatinFont(),
			description: locales.LatinFontDescription(),
			current:     values.LatinFont,
			buttonLabel: cmp.Or(values.LatinFont, locales.SystemDefault()),
			defaultNote: locales.SystemDefaultNote(styleFallback),
			kind:        appsettings.SetLatinFont,
		}
	}
}

// fontPickerRows renders the Latin, CJK, and Code font picker rows.
func (s *State) fontPickerRows(c *ui.Context, semantic theme.Theme) {
	for _, slot := range []fontSlot{fontSlotLatin, fontSlotCJK, fontSlotCode} {
		s.fontPickerRow(c, semantic, slot)
	}
	s.fontPicker.wasSlot = s.fontPicker.slot
}

// fontPickerRow renders one font slot SettingRow and its searchable font
// selector popover.
func (s *State) fontPickerRow(c *ui.Context, semantic theme.Theme, slot fontSlot) {
	spec := s.fontSlotSpec(slot)
	var reset func()
	if spec.current != "" {
		reset = func() { s.chooseSlotFont(spec.kind, "") }
	}
	var trigger ui.Element
	components.SettingRow{
		Label:       spec.label,
		Description: spec.description,
		Reset:       reset,
		ResetIcon:   components.IconUndo.SVG(),
		Control: func() {
			trigger = components.ChoiceButton{
				Key:      spec.key,
				Label:    spec.buttonLabel,
				Selected: s.fontPicker.slot == slot,
				Animate:  s.motion(c),
				Size:     components.MediumButton,
				Action: func() {
					if s.fontPicker.slot == slot {
						s.closeFontPicker()
						return
					}
					s.fontPicker.slot = slot
					s.fontPicker.query = ""
					s.fontPicker.active = 0
				},
			}.View(c, semantic)
		},
	}.View(c, semantic)

	shown := s.fontPicker.slot == slot
	if shown {
		items := s.fontPickerItems(spec)
		s.handleFontPickerKeys(c, spec, items)
		ui.PopoverBase(c.Key(spec.key+"-popover"), trigger, &shown, func(panel ui.Element) {
			s.fontPickerPanel(c, semantic, panel, spec, items)
		})
	}
	if !shown && s.fontPicker.slot == slot {
		s.closeFontPicker()
	}
}

func (s *State) chooseSlotFont(kind appsettings.AppearanceKind, family string) {
	s.apply(appsettings.NewAppearanceChange(appsettings.AppearanceChange{
		Kind: kind,
		Font: family,
	}))
}

func (s *State) fontPickerItems(spec fontSlotSpec) []fontPickerItem {
	selected := spec.current
	query := fold(s.fontPicker.query)
	matches := func(str string) bool {
		return query == "" || containsFold(str, query)
	}

	var items []fontPickerItem
	sysLabel := locales.SystemDefault()
	if matches(sysLabel + " " + spec.defaultNote) {
		items = append(items, fontPickerItem{
			key:      "default",
			family:   "",
			label:    sysLabel,
			note:     spec.defaultNote,
			selected: selected == "",
		})
	}

	// Collect kept managed families so we can tag them and surface any not
	// already in SystemFonts (for headless/test runs).
	keptManaged := map[string]bool{}
	for _, row := range s.Fonts {
		if row.Kept {
			keptManaged[strings.ToLower(row.Face.Family)] = true
		}
	}

	families := slices.Clone(s.SystemFonts)
	if len(families) == 0 {
		for _, row := range s.Fonts {
			if row.Kept {
				families = append(families, ui.FontFamily{Name: row.Face.Family, Registered: true})
			}
		}
		slices.SortFunc(families, func(a, b ui.FontFamily) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Name, b.Name))
		})
	}
	if spec.preferMono {
		slices.SortStableFunc(families, func(a, b ui.FontFamily) int {
			if a.Monospaced == b.Monospaced {
				return 0
			}
			if a.Monospaced {
				return -1
			}
			return 1
		})
	}

	seen := map[string]bool{}
	for _, f := range families {
		name := strings.TrimSpace(f.Name)
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		low := strings.ToLower(name)
		if seen[low] {
			continue
		}
		seen[low] = true
		if !matches(name) {
			continue
		}
		badge := ""
		if f.Registered || keptManaged[low] {
			badge = locales.FontBadgeDownloaded()
		} else if f.Monospaced {
			badge = locales.FontBadgeMono()
		}
		items = append(items, fontPickerItem{
			key:      "font-" + name,
			family:   name,
			label:    name,
			badge:    badge,
			selected: selected != "" && strings.EqualFold(selected, name),
		})
	}
	return items
}

func (s *State) handleFontPickerKeys(c *ui.Context, spec fontSlotSpec, items []fontPickerItem) {
	if c.Shortcut(0, ui.KeyEscape) {
		s.closeFontPicker()
		return
	}
	if len(items) == 0 {
		s.fontPicker.active = 0
		return
	}
	if s.fontPicker.active >= len(items) {
		s.fontPicker.active = len(items) - 1
	}
	if s.fontPicker.active < 0 {
		s.fontPicker.active = 0
	}
	if c.Shortcut(0, ui.KeyDown) {
		s.fontPicker.active = (s.fontPicker.active + 1) % len(items)
	}
	if c.Shortcut(0, ui.KeyUp) {
		s.fontPicker.active = (s.fontPicker.active - 1 + len(items)) % len(items)
	}
	if c.Shortcut(0, ui.KeyEnter) {
		picked := items[s.fontPicker.active]
		s.chooseSlotFont(spec.kind, picked.family)
		s.closeFontPicker()
	}
}

func (s *State) fontPickerPanel(c *ui.Context, semantic theme.Theme, panel ui.Element, spec fontSlotSpec, items []fontPickerItem) {
	scale := s.Theme.UIFontSize
	k := scale / theme.DefaultUIFontSize
	pad := theme.Space08.DIPs(scale)
	controls := theme.DefaultControls.Scaled(scale)
	animate := s.motion(c)

	components.ElevatedSurface(panel, semantic, scale, components.PopoverElevation)
	panel.Width(310*k).MaxWidthPercent(100).Padding(pad).
		Margin(theme.Space04.DIPs(scale), 0, 0, 0).
		Role(ui.RoleDialog).Label(spec.label)
	if animate {
		panel.Transition(components.PopoverTransition(scale))
	}
	panel.Children(func() {
		ui.Column(c).WidthPercent(100).MinWidth(0).Gap(theme.Space08.DIPs(scale)).Children(func() {
			components.TextField{
				Key:         spec.key + "-search",
				Label:       locales.SearchFonts(),
				Placeholder: locales.SearchFonts(),
				Value:       &s.fontPicker.query,
				Icon:        components.IconSearch.SVG(),
				ClearIcon:   components.IconClose.SVG(),
				Animate:     animate,
				AutoFocus:   s.fontPicker.wasSlot != spec.slot,
				Changed: func() {
					s.fontPicker.active = 0
				},
			}.View(c, semantic)

			if len(items) == 0 {
				ui.Row(c).WidthPercent(100).Padding(theme.Space12.DIPs(scale), theme.Space08.DIPs(scale)).
					Justify(ui.Center).Children(func() {
					components.Label(c, locales.NoMatchingFonts(), theme.TextSmall, semantic.Text.Muted)
				})
				return
			}

			ui.Scroll(c).Key(spec.key + "-list").WidthPercent(100).MaxHeight(260*k).
				Scrollbars(true).ScrollbarAxes(false, true).
				TrackScroll(&s.fontPicker.scroll).Children(func() {
				ui.Column(c).WidthPercent(100).Gap(theme.Space02.DIPs(scale)).Children(func() {
					for i, item := range items {
						s.fontPickerOption(c, semantic, spec, item, i == s.fontPicker.active, controls, k, animate)
					}
				})
			})
		})
	})
}

func (s *State) fontPickerOption(
	c *ui.Context,
	semantic theme.Theme,
	spec fontSlotSpec,
	item fontPickerItem,
	highlighted bool,
	controls theme.ControlMetrics,
	k float32,
	animate bool,
) {
	scale := s.Theme.UIFontSize
	row := ui.ButtonBase(c.Key(item.key)).Role(ui.RoleOption).Label(item.label).Selected(item.selected).
		WidthPercent(100).MinWidth(0).MinHeight(controls.Height).
		Padding(theme.Space04.DIPs(scale), theme.Space08.DIPs(scale)).
		Gap(theme.Space08.DIPs(scale)).AlignItems(ui.Center).
		Radius(controls.Radius).KeepFocus().FocusRing(false)

	hovered := row.Hovered() || highlighted
	switch {
	case item.selected:
		row.Background(semantic.Element.Selected)
	case hovered:
		hover := components.HoverAmount(row, hovered, animate)
		row.Background(semantic.GhostElement.Hover.Alpha(hover))
	default:
		components.HoverAmount(row, false, animate)
	}

	row.Children(func() {
		mark := ui.Box(c).Size(14*k, 14*k).Shrink(0).AlignItems(ui.Center).Justify(ui.Center)
		if item.selected {
			mark.Children(func() {
				ui.Icon(c, components.IconCheck.SVG()).FontSize(14 * k).TextColor(semantic.Accent.Foreground)
			})
		}
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			components.Label(c, item.label, theme.TextSmall, semantic.Text.Default).SingleLine()
			if item.note != "" {
				components.Label(c, item.note, theme.TextXSmall, semantic.Text.Muted).SingleLine()
			}
		})
		if item.badge != "" {
			components.BadgeFrame(ui.Box(c).Background(semantic.Tag.Background), scale).
				AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				components.CenteredLabel(c, item.badge, theme.TextXSmall, semantic.Tag.Foreground)
			})
		}
	})
	if row.Clicked() {
		s.chooseSlotFont(spec.kind, item.family)
		s.closeFontPicker()
	}
}
