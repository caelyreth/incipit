package components

import (
	"math"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/app/keymap"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/ekesti/etch/gfx/geom"
	"github.com/ekesti/etch/kit/overlay"
	sysinput "github.com/ekesti/etch/sys/input"
	sysmenu "github.com/ekesti/etch/sys/menu"
	"github.com/ekesti/etch/ui"
	"github.com/ekesti/etch/ui/uitest"
)

func TestMenuSysMenuConversion(t *testing.T) {
	t.Parallel()
	var m Menu
	clicked := false
	m.Item("Open", func() { clicked = true }).ID("open").Shortcut(sysinput.ModSuper, sysinput.KeyO).Icon(IconPin.MenuIcon())
	m.Separator()
	m.Item("Flag", nil).Checked(true)
	m.Item("Mode", nil).Radio(true)
	m.Submenu("More", func(sub *Menu) {
		sub.Item("Inner", nil).Disabled(true).Icon(IconFolder.TintedMenuIcon(ui.Hex(0x3B82F6)))
	})
	m.Palette("Color", func(pal *Menu) {
		pal.Item("Red", nil).Swatch(ui.Hex(0xEF4444)).Radio(true)
	})

	sm := m.sysMenu(nil)
	items := sm.Items()
	if len(items) != 6 {
		t.Fatalf("sysMenu items len = %d, want 6", len(items))
	}
	if items[0].Label != "Open" || items[0].Accelerator != "Super+o" || items[0].Icon == nil {
		t.Fatalf("item 0 = %+v, want Open Super+o with Icon", items[0])
	}
	if items[0].Icon != nativeMenuIcon(IconPin.MenuIcon()) {
		t.Fatal("expected nativeMenuIcon to reuse cached template icon")
	}
	items[0].Click(items[0], nil)
	if !clicked {
		t.Fatal("expected item 0 Click to invoke onSelect")
	}
	if items[1].Type != sysmenu.MenuItemSeparator {
		t.Fatalf("item 1 type = %q, want separator", items[1].Type)
	}
	if items[2].Type != sysmenu.MenuItemCheckbox || !items[2].Checked {
		t.Fatalf("item 2 = %+v, want checked checkbox", items[2])
	}
	if items[3].Type != sysmenu.MenuItemRadio || !items[3].Checked {
		t.Fatalf("item 3 = %+v, want checked radio", items[3])
	}
	if items[4].Type != sysmenu.MenuItemSubmenu || len(items[4].Submenu) != 1 || !items[4].Submenu[0].Disabled || items[4].Submenu[0].Icon == nil {
		t.Fatalf("item 4 = %+v, want submenu with 1 disabled item and Icon", items[4])
	}
	if items[5].Type != sysmenu.MenuItemSubmenu || !items[5].Palette || len(items[5].Submenu) != 1 {
		t.Fatalf("item 5 = %+v, want MenuItemSubmenu + Palette=true with 1 swatch", items[5])
	}
	sw := items[5].Submenu[0]
	if sw.Swatch != "#ef4444" || sw.Type != sysmenu.MenuItemRadio || !sw.Checked {
		t.Fatalf("swatch 0 = %+v, want #ef4444 checked radio", sw)
	}
}

func TestMenuCallbacksBumpReactiveRevision(t *testing.T) {
	t.Parallel()
	rev := ui.NewState(uint64(0))
	var m Menu
	clicks := 0
	m.Item("Select", func() { clicks++ })

	items := m.overlayItems(rev)
	if len(items) != 1 || items[0].OnSelect == nil {
		t.Fatalf("overlayItems = %+v", items)
	}
	items[0].OnSelect()
	if clicks != 1 || rev.Peek() != 1 {
		t.Fatalf("after overlay OnSelect: clicks=%d rev=%d", clicks, rev.Peek())
	}

	sm := m.sysMenu(rev)
	sItems := sm.Items()
	if len(sItems) != 1 || sItems[0].Click == nil {
		t.Fatalf("sysItems = %+v", sItems)
	}
	sItems[0].Click(sItems[0], nil)
	if clicks != 2 || rev.Peek() != 2 {
		t.Fatalf("after sysMenu Click: clicks=%d rev=%d", clicks, rev.Peek())
	}
}

func TestOverlayItemsMarksAndIconsPerLevel(t *testing.T) {
	t.Parallel()
	var m Menu
	m.Item("Plain", nil)
	m.Item("Checked", nil).Checked(true)
	m.Item("WithIcon", nil).Icon(IconPin.MenuIcon())
	m.Separator()
	m.Submenu("More", func(sub *Menu) {
		sub.Item("SubPlain", nil).Checked(false).Radio(false)
		sub.Item("SubIcon", nil).Icon(IconFolder.MenuIcon())
	})

	items := m.overlayItems(nil)
	if len(items) != 5 {
		t.Fatalf("items len = %d, want 5", len(items))
	}
	for _, idx := range []int{0, 1, 2, 4} {
		d, ok := items[idx].Data.(overlayMenuItemData)
		if !ok {
			t.Fatalf("item %d Data type = %T, want overlayMenuItemData", idx, items[idx].Data)
		}
		if !d.hasMarks || !d.hasIcons {
			t.Fatalf("level 0 item %d metadata = %+v, want hasMarks=true hasIcons=true", idx, d)
		}
	}
	sub := items[4].Children
	if len(sub) != 2 {
		t.Fatalf("submenu len = %d, want 2", len(sub))
	}
	for i, it := range sub {
		d, ok := it.Data.(overlayMenuItemData)
		if !ok {
			t.Fatalf("submenu item %d Data type = %T, want overlayMenuItemData", i, it.Data)
		}
		if d.hasMarks || !d.hasIcons {
			t.Fatalf("submenu item %d metadata = %+v, want hasMarks=false hasIcons=true", i, d)
		}
	}
}

func TestIncipitFlyoutMenuPresentationAndSubmenuPad(t *testing.T) {
	t.Parallel()
	settings := theme.DefaultSettings()
	settings.DrawnMenus = true
	semantic := settings.Semantic()

	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		theme.Provide(c, settings, semantic, func() {
			Menus(c, semantic, true, func() {
				AttachMenu(c, semantic, "Actions", func(m *Menu) {
					m.Item("Open", nil)
					m.Submenu("More", func(sub *Menu) {
						sub.Item("Inside", nil)
					})
				}, func(c *ui.Ctx, h ui.Handle, _ bool, toggle func()) {
					h.Pos(20, 16).Size(ui.Px(80), ui.Px(28)).OnClick(func(*ui.InputEvent) {
						toggle()
					}).Body(func() {
						ui.Text(c, "Actions", ui.TextStyle{Size: 13})
					})
				})
			})
		})
	}, uitest.TestViewOptions{Width: 420, Height: 320, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatalf("NewTestView: %v", err)
	}
	defer tv.Close()
	host := tv.EnableFlyouts()
	tv.StepFrame(0)

	trig, ok := tv.FindByText("Actions")
	if !ok {
		t.Fatal("trigger Actions not found")
	}
	tv.Click(trig)

	if len(host.Opened) != 1 {
		t.Fatalf("opened flyouts = %d, want 1", len(host.Opened))
	}
	root := host.Opened[0]
	wantRadius := theme.DefaultControls.PanelRadius
	if !root.Spec.Material || root.Spec.Radius != wantRadius || !root.Spec.FadeIn {
		t.Fatalf("root flyout spec = %+v, want Material=true Radius=%v FadeIn=true", root.Spec, wantRadius)
	}

	// Verify minimum panel width (180*k) inside the flyout view.
	rootTree := root.AccessTree()
	var menuBounds, moreBounds geom.RectF
	if rootTree != nil {
		for _, n := range rootTree.Nodes {
			if n.Role == sysinput.RoleMenu {
				menuBounds = geom.RectF{X: float64(n.Bounds.X), Y: float64(n.Bounds.Y), W: float64(n.Bounds.W), H: float64(n.Bounds.H)}
			}
			if n.Role == sysinput.RoleMenuItem && n.Label == "More" {
				moreBounds = geom.RectF{X: float64(n.Bounds.X), Y: float64(n.Bounds.Y), W: float64(n.Bounds.W), H: float64(n.Bounds.H)}
			}
		}
	}
	if menuBounds.W < 180 {
		t.Fatalf("flyout menu width = %v, want >= 180", menuBounds.W)
	}
	if moreBounds.W <= 0 || moreBounds.H <= 0 {
		t.Fatalf("More submenu row bounds = %+v, want non-empty", moreBounds)
	}

	// Hover the "More" submenu item inside the root flyout to open child flyout.
	root.DispatchEvent(uitest.Event{
		Kind: uitest.PointerMove,
		X:    moreBounds.X + moreBounds.W/2,
		Y:    moreBounds.Y + moreBounds.H/2,
	})
	root.StepFrame()

	if len(host.Opened) != 2 {
		t.Fatalf("opened flyouts after submenu hover = %d, want 2", len(host.Opened))
	}
	sub := host.Opened[1]
	if sub.Parent != root {
		t.Fatal("expected submenu flyout Parent to be root flyout")
	}
	if !sub.Spec.Material || sub.Spec.Radius != wantRadius || !sub.Spec.FadeIn {
		t.Fatalf("submenu flyout spec = %+v, want Material=true Radius=%v FadeIn=true", sub.Spec, wantRadius)
	}
	wantPad := float64(theme.Space04.DIPs(theme.DefaultUIFontSize) + 1 + Rim)
	if math.Abs(sub.Spec.Anchor.Y-(moreBounds.Y-wantPad)) > 0.01 ||
		math.Abs(sub.Spec.Anchor.H-(moreBounds.H+2*wantPad)) > 0.01 {
		t.Fatalf("submenu Anchor = %+v, want Y=%v H=%v (row=%+v pad=%v)",
			sub.Spec.Anchor, moreBounds.Y-wantPad, moreBounds.H+2*wantPad, moreBounds, wantPad)
	}
}

func TestIncipitContextMenuAndMenuButtonFlyout(t *testing.T) {
	t.Parallel()
	settings := theme.DefaultSettings()
	settings.DrawnMenus = true
	semantic := settings.Semantic()

	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		theme.Provide(c, settings, semantic, func() {
			Menus(c, semantic, true, func() {
				ui.Col(c).Size(ui.Fill, ui.Fill).Body(func() {
					AttachContextMenu(c, semantic, "Target", func(m *Menu) {
						m.Item("Copy", nil)
					}, func(c *ui.Ctx, h ui.Handle) {
						h.Size(ui.Px(120), ui.Px(40)).Body(func() {
							ui.Text(c, "RightClickTarget", ui.TextStyle{Size: 13})
						})
					})
					MenuButton{
						Key:   "mb",
						Label: "More",
						Icon:  IconSettings.SVG(),
						Build: func(m *Menu) {
							m.Item("Prefs", nil)
						},
					}.View(c, semantic)
				})
			})
		})
	}, uitest.TestViewOptions{Width: 420, Height: 320, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatalf("NewTestView: %v", err)
	}
	defer tv.Close()
	host := tv.EnableFlyouts()
	tv.StepFrame(0)

	target, ok := tv.FindByText("RightClickTarget")
	if !ok {
		t.Fatal("RightClickTarget not found")
	}
	tv.RightClick(target)
	if len(host.Opened) != 1 {
		t.Fatalf("context menu flyouts = %d, want 1", len(host.Opened))
	}
	ctxFl := host.Opened[0]
	wantRadius := theme.DefaultControls.PanelRadius
	if !ctxFl.Spec.Material || ctxFl.Spec.Radius != wantRadius || !ctxFl.Spec.FadeIn {
		t.Fatalf("context flyout spec = %+v, want Material=true Radius=%v FadeIn=true", ctxFl.Spec, wantRadius)
	}
	ctxFl.Close()

	btn, ok := tv.FindByRole(sysinput.RoleButton, "More")
	if !ok {
		t.Fatal("MenuButton not found")
	}
	tv.Click(btn)
	if len(host.Opened) != 2 {
		t.Fatalf("MenuButton flyouts = %d, want 2", len(host.Opened))
	}
	mbFl := host.Opened[1]
	if !mbFl.Spec.Material || mbFl.Spec.Radius != wantRadius || !mbFl.Spec.FadeIn {
		t.Fatalf("MenuButton flyout spec = %+v, want Material=true Radius=%v FadeIn=true", mbFl.Spec, wantRadius)
	}
}

func TestIncipitMenuContainerMaterialAndShadowModes(t *testing.T) {
	t.Parallel()
	semantic := theme.DefaultSettings().Semantic()
	scale := theme.DefaultUIFontSize

	renderSample := func(backdrop ui.Color, st overlay.OverlayState) (insideR, belowR uint8) {
		tv, err := uitest.NewTestView(func(c *ui.Ctx) {
			ui.Box(c).Size(ui.Fill, ui.Fill).Bg(backdrop).Body(func() {
				h := ui.Col(c).Pos(20, 10).Size(ui.Px(180), ui.Px(80))
				renderIncipitMenuContainer(c, h, st, semantic, scale)
				h.Body(func() {
					ui.Box(c).Size(ui.Px(100), ui.Px(20))
				})
			})
		}, uitest.TestViewOptions{Width: 220, Height: 140, Scale: 1, Backend: "software"})
		if err != nil {
			t.Fatalf("NewTestView: %v", err)
		}
		defer tv.Close()
		tv.StepFrame(0)
		img := tv.Screenshot()
		return img.NRGBAAt(60, 40).R, img.NRGBAAt(60, 96).R
	}

	flyoutState := overlay.OverlayState{
		Open:        true,
		InFlyout:    true,
		HasMaterial: true,
		Progress:    ui.Float{}, // zero in flyout mode — container must still be visible!
	}
	matBlackR, _ := renderSample(ui.Hex(0x000000), flyoutState)
	matWhiteR, shadowFlyoutR := renderSample(ui.Hex(0xFFFFFF), flyoutState)
	diff := int(matWhiteR) - int(matBlackR)
	// 15% material bleed-through over 0 vs 255 => ~38.
	if diff < 34 || diff > 42 {
		t.Fatalf("flyout HasMaterial bleed-through diff = %d (white=%d, black=%d), want ~38", diff, matWhiteR, matBlackR)
	}
	if shadowFlyoutR != 255 {
		t.Fatalf("flyout mode below-panel R = %d, want 255 (no inner drop shadow)", shadowFlyoutR)
	}

	fallbackState := overlay.OverlayState{
		Open:        true,
		InFlyout:    false,
		HasMaterial: false,
		Progress:    ui.Float{}.Add(nil, 1),
	}
	opBlackR, _ := renderSample(ui.Hex(0x000000), fallbackState)
	opWhiteR, shadowFallbackR := renderSample(ui.Hex(0xFFFFFF), fallbackState)
	if opWhiteR != opBlackR {
		t.Fatalf("opaque fallback panel differed over white/black: white=%d black=%d", opWhiteR, opBlackR)
	}
	if shadowFallbackR >= 255 {
		t.Fatalf("in-window fallback below-panel R = %d, want < 255 (inner drop shadow)", shadowFallbackR)
	}
}

func TestIncipitMenuColumnAlignmentAndPalette(t *testing.T) {
	t.Parallel()
	settings := theme.DefaultSettings()
	settings.DrawnMenus = true
	semantic := settings.Semantic()
	pickedSwatch := ""

	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		theme.Provide(c, settings, semantic, func() {
			Menus(c, semantic, true, func() {
				AttachMenu(c, semantic, "Menu", func(m *Menu) {
					m.Item("CheckedItem", nil).Checked(true)
					m.Item("IconItem", nil).Icon(IconPin.MenuIcon())
					m.Item("PlainItem", nil)
					m.Item("DangerDisabled", nil).Icon(IconTrash.TintedMenuIcon(ui.Hex(0xEF4444))).Danger().Disabled(true)
					m.Separator()
					m.Palette("Color", func(pal *Menu) {
						pal.Item("DarkSwatch", nil).Swatch(ui.Hex(0x1E293B)).Radio(true)
						pal.Item("LightSwatch", func() { pickedSwatch = "light" }).Swatch(ui.Hex(0xF8FAFC)).Radio(false)
					}).Icon(IconPalette.MenuIcon())
					m.Submenu("Sub", func(sub *Menu) {
						sub.Item("SubChild", nil)
					}).Shortcut(sysinput.ModSuper, sysinput.KeyD)
				}, func(c *ui.Ctx, h ui.Handle, _ bool, toggle func()) {
					h.Pos(16, 12).Size(ui.Px(80), ui.Px(28)).OnClick(func(*ui.InputEvent) {
						toggle()
					}).Body(func() {
						ui.Text(c, "Menu", ui.TextStyle{Size: 13})
					})
				})
			})
		})
	}, uitest.TestViewOptions{Width: 460, Height: 420, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatalf("NewTestView: %v", err)
	}
	defer tv.Close()
	tv.StepFrame(0)

	trig, ok := tv.FindByText("Menu")
	if !ok {
		t.Fatal("trigger Menu not found")
	}
	tv.Click(trig)
	tv.Settle()

	menuNode, ok := tv.FindByRole(sysinput.RoleMenu, "Menu")
	if !ok {
		t.Fatal("RoleMenu not found")
	}
	if menuNode.Bounds.W < 180 {
		t.Fatalf("menu panel width = %v, want >= 180", menuNode.Bounds.W)
	}

	// All item label text nodes (Text!="") must share the exact same X
	// when marks + icons columns are present.
	textX := map[string]float64{}
	for _, n := range tv.View().Dev().TreeSnapshot() {
		if n.Text != "" {
			textX[n.Text] = n.Bounds.X
		}
	}
	for _, lbl := range []string{"CheckedItem", "IconItem", "PlainItem", "DangerDisabled"} {
		if _, ok := textX[lbl]; !ok {
			t.Fatalf("missing text node %q in TreeSnapshot (%+v)", lbl, textX)
		}
	}
	if textX["CheckedItem"] != textX["IconItem"] || textX["IconItem"] != textX["PlainItem"] || textX["PlainItem"] != textX["DangerDisabled"] {
		t.Fatalf("label X alignment mismatch: checked=%v icon=%v plain=%v danger=%v",
			textX["CheckedItem"], textX["IconItem"], textX["PlainItem"], textX["DangerDisabled"])
	}
	// menuX + Rim(1) + inset(5) + across(8) + mark(16) + gap(8) + icon(16) + gap(8) = menuX + 62.
	wantLabelX := menuNode.Bounds.X + 62
	if math.Abs(textX["IconItem"]-wantLabelX) > 0.5 {
		t.Fatalf("label X = %v, want %v (menuX=%v)", textX["IconItem"], wantLabelX, menuNode.Bounds.X)
	}

	// Palette first swatch disc (Bounds.X + paletteRingOut = Bounds.X + 2.5) must align
	// directly with the icon column: labelX - gap(8) - icon(16) = menuX + 38.
	if _, ok := tv.FindByRole(sysinput.RoleMenuItemRadio, "DarkSwatch"); ok {
		t.Fatalf("unexpected RoleMenuItemRadio for swatch")
	}
	radios := tv.FindAllByRole(sysinput.RoleRadio)
	if len(radios) != 2 {
		t.Fatalf("swatch radios = %d, want 2", len(radios))
	}
	darkSw, lightSw := radios[0], radios[1]
	if !darkSw.IsChecked() || lightSw.IsChecked() {
		t.Fatalf("swatch checked states = (%v, %v), want (true, false)", darkSw.IsChecked(), lightSw.IsChecked())
	}
	wantIconX := textX["IconItem"] - 24
	gotSwatchDiscX := darkSw.Bounds.X + 2.5
	if math.Abs(gotSwatchDiscX-wantIconX) > 0.5 {
		t.Fatalf("palette first swatch disc X = %v, want %v (aligned under icon column)", gotSwatchDiscX, wantIconX)
	}
	// Second swatch disc is paletteGap (9px) after first disc: 16 + 9 = 25px center-to-center.
	if math.Abs((lightSw.Bounds.X-darkSw.Bounds.X)-25) > 0.5 {
		t.Fatalf("swatch center spacing = %v, want 25 (16+9)", lightSw.Bounds.X-darkSw.Bounds.X)
	}

	// Clicking the light swatch invokes its callback and closes the menu.
	tv.Click(lightSw)
	tv.Settle()
	if pickedSwatch != "light" {
		t.Fatalf("pickedSwatch = %q, want light", pickedSwatch)
	}
	if _, stillOpen := tv.FindByRole(sysinput.RoleMenu, "Menu"); stillOpen {
		t.Fatal("expected menu to close after clicking palette swatch")
	}
}

func TestRelativeLuminanceThresholds(t *testing.T) {
	t.Parallel()
	if lum := relativeLuminance(ui.RGBA(0, 0, 0, 1)); lum != 0 {
		t.Fatalf("black luminance = %v, want 0", lum)
	}
	if lum := relativeLuminance(ui.RGBA(1, 1, 1, 1)); math.Abs(lum-1) > 1e-6 {
		t.Fatalf("white luminance = %v, want 1", lum)
	}
	dark := ui.Hex(0x1E293B)
	if lum := relativeLuminance(dark); lum >= 0.4 {
		t.Fatalf("dark swatch luminance = %v, want < 0.4", lum)
	}
	// Disabled dark swatch (alpha 0.4) must keep the same unpremultiplied luminance (< 0.4).
	if lum := relativeLuminance(dark.WithAlpha(0.4)); lum >= 0.4 {
		t.Fatalf("disabled dark swatch luminance = %v, want < 0.4", lum)
	}
	light := ui.Hex(0xF8FAFC)
	if lum := relativeLuminance(light); lum < 0.4 {
		t.Fatalf("light swatch luminance = %v, want >= 0.4", lum)
	}
}

func TestColorHexCSSUnpremultipliesAlpha(t *testing.T) {
	t.Parallel()
	if got := colorHexCSS(ui.RGBA(1, 0.5, 0, 0.5)); got != "#ff800080" {
		t.Fatalf("colorHexCSS(RGBA(1, 0.5, 0, 0.5)) = %q, want #ff800080", got)
	}
	if got := colorHexCSS(ui.Hex(0x3B82F6)); got != "#3b82f6" {
		t.Fatalf("colorHexCSS(Hex(0x3B82F6)) = %q, want #3b82f6", got)
	}
}

func TestIncipitMenuPaletteArrowNavigation(t *testing.T) {
	t.Parallel()
	settings := theme.DefaultSettings()
	settings.DrawnMenus = true
	semantic := settings.Semantic()
	picked := ""

	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		theme.Provide(c, settings, semantic, func() {
			Menus(c, semantic, true, func() {
				AttachMenu(c, semantic, "Menu", func(m *Menu) {
					m.Item("Top", nil)
					m.Palette("Color", func(pal *Menu) {
						pal.Item("First", func() { picked = "first" }).Swatch(ui.Hex(0xEF4444)).Radio(true)
						pal.Item("Second", func() { picked = "second" }).Swatch(ui.Hex(0x3B82F6)).Radio(false)
					})
				}, func(c *ui.Ctx, h ui.Handle, _ bool, toggle func()) {
					h.Pos(16, 12).Size(ui.Px(80), ui.Px(28)).OnClick(func(*ui.InputEvent) {
						toggle()
					}).Body(func() {
						ui.Text(c, "Menu", ui.TextStyle{Size: 13})
					})
				})
			})
		})
	}, uitest.TestViewOptions{Width: 400, Height: 300, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatalf("NewTestView: %v", err)
	}
	defer tv.Close()
	tv.StepFrame(0)

	tv.Click(tv.MustFindByText(t, "Menu"))
	tv.Settle()

	tv.Hover(tv.MustFindByRole(t, sysinput.RoleMenuItem, "Color"))
	tv.StepFrame(16 * time.Millisecond)
	tv.PressKey(sysinput.KeyRight)
	tv.PressKey(sysinput.KeyEnter)
	tv.Settle()

	if picked != "second" {
		t.Fatalf("picked after Down, Down, Right, Enter = %q, want second", picked)
	}
}

func TestIncipitMenuNearBoundaryFullWidthAndNoShortcutOverlap(t *testing.T) {
	t.Parallel()
	settings := theme.DefaultSettings()
	settings.DrawnMenus = true
	semantic := settings.Semantic()

	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		theme.Provide(c, settings, semantic, func() {
			Menus(c, semantic, true, func() {
				AttachContextMenu(c, semantic, "Sheet", func(m *Menu) {
					MenuItem(m.Item("Open", nil), IconPin)
					MenuItem(m.Item("Open Aside", nil), IconSettings)
					MenuItem(m.Item("Show in Group", nil), IconFolder)
					MenuItem(m.Item("Duplicate", nil).Shortcut(sysinput.ModSuper, sysinput.KeyD), IconPin)
					MenuItem(m.Item("Export...", nil).Shortcut(sysinput.ModSuper|sysinput.ModShift, sysinput.KeyE), IconExport)
					MenuItem(m.Item("Move to Trash with 8 Sheets", nil).Danger().Shortcut(sysinput.ModSuper, sysinput.KeyBackspace), IconTrash)
				}, func(c *ui.Ctx, h ui.Handle) {
					h.Size(ui.Fill, ui.Fill)
				})
			})
		})
	}, uitest.TestViewOptions{Width: 480, Height: 320, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatalf("NewTestView: %v", err)
	}
	defer tv.Close()
	tv.StepFrame(0)

	// Right-click very close to the bottom-right edge (in-window Portal fallback, as in --live).
	tv.RightClickAt(450, 290)
	tv.StepFrame(0)

	menuNode, ok := tv.FindByRole(sysinput.RoleMenu, "Sheet")
	if !ok {
		t.Fatal("expected context menu to open")
	}
	if menuNode.Bounds.W <= 200 {
		t.Fatalf("menu width = %v, want > 200 to fit full labels + shortcuts without collapsing to 180", menuNode.Bounds.W)
	}
	if menuNode.Bounds.X+menuNode.Bounds.W > 480 {
		t.Fatalf("menu overflows right edge: %+v", menuNode.Bounds)
	}
	if menuNode.Bounds.Y+menuNode.Bounds.H > 320 {
		t.Fatalf("menu overflows bottom edge: %+v", menuNode.Bounds)
	}

	// Verify every label and shortcut has positive width and never overlaps.
	snap := tv.View().Dev().TreeSnapshot()
	byText := map[string]geom.RectF{}
	for _, n := range snap {
		if n.Kind == "Text" && n.Label != "" {
			byText[n.Label] = n.Bounds
		}
	}
	for _, lbl := range []string{"Open Aside", "Show in Group", "Duplicate", "Export...", "Move to Trash with 8 Sheets"} {
		r, ok := byText[lbl]
		if !ok || r.W < 40 {
			t.Fatalf("label %q bounds = %+v (found=%v), want full uncrushed width", lbl, r, ok)
		}
	}
	spellShortcut := func(mods sysinput.Modifiers, key sysinput.Key) string {
		name, ok := key.Name()
		if !ok || name == "" {
			t.Fatalf("shortcut key %v has no name", key)
		}
		nm := keymap.NormalizeModifiers(mods, keymap.PlatformCurrent)
		got := keymap.Spell(keymap.NewChord(name, nm), keymap.PlatformCurrent)
		if got == "" {
			t.Fatalf("shortcut (%v, %v) formatted empty", mods, key)
		}
		return got
	}
	for _, pair := range []struct {
		label string
		mods  sysinput.Modifiers
		key   sysinput.Key
	}{
		{"Duplicate", sysinput.ModSuper, sysinput.KeyD},
		{"Export...", sysinput.ModSuper | sysinput.ModShift, sysinput.KeyE},
		{"Move to Trash with 8 Sheets", sysinput.ModSuper, sysinput.KeyBackspace},
	} {
		shortcut := spellShortcut(pair.mods, pair.key)
		lr, lok := byText[pair.label]
		sr, sok := byText[shortcut]
		if !lok || !sok {
			t.Fatalf("missing pair (%q, %q): label=%v shortcut=%v", pair.label, shortcut, lok, sok)
		}
		if lr.X+lr.W > sr.X-12 {
			t.Fatalf("label %q (%+v) overlaps/crowds shortcut %q (%+v)", pair.label, lr, shortcut, sr)
		}
	}
}
