package main

import (
	"encoding/json"
	"testing"
)

func assertInsideWorkArea(t *testing.T, r, work Rect) {
	t.Helper()
	if !r.Valid() {
		t.Fatalf("bounds %+v must have positive width and height", r)
	}
	if r.Left < work.Left || r.Top < work.Top || r.Right > work.Right || r.Bottom > work.Bottom {
		t.Fatalf("bounds %+v exceed work area %+v", r, work)
	}
}

func TestResolveWindowPlacementDefaultsAcrossDPIAndScreens(t *testing.T) {
	cases := []struct {
		name      string
		mon       MonitorInfo
		wantMinW  int
		wantMaxW  int
		wantMinH  int
		wantMaxH  int
	}{
		{
			name:     "1080p_100pct_with_bottom_taskbar",
			mon:      MonitorInfo{WorkArea: Rect{0, 0, 1920, 1040}, DPI: 96, Primary: true},
			wantMinW: 1380, wantMaxW: 1380,
			wantMinH: 915, wantMaxH: 916, // 1040 * 88 / 100 = 915
		},
		{
			name:     "1440p_125pct_with_bottom_taskbar",
			mon:      MonitorInfo{WorkArea: Rect{0, 0, 2560, 1390}, DPI: 120, Primary: true},
			wantMinW: 1725, wantMaxW: 1725, // 1380 * 1.25
			wantMinH: 1175, wantMaxH: 1175, // 940 * 1.25
		},
		{
			name:     "4k_150pct_with_bottom_taskbar",
			mon:      MonitorInfo{WorkArea: Rect{0, 0, 3840, 2100}, DPI: 144, Primary: true},
			wantMinW: 2070, wantMaxW: 2070, // 1380 * 1.5
			wantMinH: 1410, wantMaxH: 1410, // 940 * 1.5
		},
		{
			name:     "4k_200pct_with_bottom_taskbar_preserves_css_viewport",
			mon:      MonitorInfo{WorkArea: Rect{0, 0, 3840, 2080}, DPI: 192, Primary: true},
			wantMinW: 2760, wantMaxW: 2760, // 1380 CSS px * 2 = 2760 physical px
			wantMinH: 1830, wantMaxH: 1831, // 2080 * 88 / 100 = 1830 (915 CSS px)
		},
		{
			name:     "single_small_screen_800x600_with_taskbar",
			mon:      MonitorInfo{WorkArea: Rect{0, 0, 800, 560}, DPI: 96, Primary: true},
			wantMinW: 800, wantMaxW: 800, // clamped to work area width
			wantMinH: 560, wantMaxH: 560, // clamped to work area height
		},
		{
			name:     "laptop_1366x768_150pct_with_bottom_taskbar",
			mon:      MonitorInfo{WorkArea: Rect{0, 0, 1366, 708}, DPI: 144, Primary: true},
			wantMinW: 1230, wantMaxW: 1243, // 1366*91/100=1243, minTrack=1230
			wantMinH: 708, wantMaxH: 708, // minTrack 840 clamped to workH 708
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := resolveWindowPlacement(nil, []MonitorInfo{tc.mon})
			if res.UsedSaved || res.Maximized {
				t.Fatalf("default placement must not mark UsedSaved/Maximized: %+v", res)
			}
			assertInsideWorkArea(t, res.Bounds, tc.mon.WorkArea)
			w, h := res.Bounds.Width(), res.Bounds.Height()
			if w < tc.wantMinW || w > tc.wantMaxW {
				t.Fatalf("unexpected width %d, want [%d, %d] (bounds=%+v)", w, tc.wantMinW, tc.wantMaxW, res.Bounds)
			}
			if h < tc.wantMinH || h > tc.wantMaxH {
				t.Fatalf("unexpected height %d, want [%d, %d] (bounds=%+v)", h, tc.wantMinH, tc.wantMaxH, res.Bounds)
			}
		})
	}
}

func TestResolveWindowPlacementSyntheticMultiMonitorNegativeCoordsAndMixedDPI(t *testing.T) {
	// Simulated dual-monitor setup:
	// - Left secondary monitor at negative X coordinates, 150% DPI (144), bottom taskbar 60px.
	// - Primary right monitor at (0,0), 100% DPI (96), bottom taskbar 40px.
	leftMon := MonitorInfo{WorkArea: Rect{-2560, 0, 0, 1380}, DPI: 144, Primary: false}
	rightPrimary := MonitorInfo{WorkArea: Rect{0, 0, 1920, 1040}, DPI: 96, Primary: true}
	dual := []MonitorInfo{leftMon, rightPrimary}

	t.Run("restores_exact_normal_bounds_on_negative_coord_monitor", func(t *testing.T) {
		saved := &WindowPlacement{Left: -2100, Top: 140, Width: 1500, Height: 980, DPI: 144, Maximized: false}
		res := resolveWindowPlacement(saved, dual)
		if !res.UsedSaved || res.Maximized {
			t.Fatalf("expected normal saved restoration, got %+v", res)
		}
		want := Rect{-2100, 140, -600, 1120}
		if res.Bounds != want || res.DPI != 144 {
			t.Fatalf("got bounds=%+v dpi=%d, want bounds=%+v dpi=144", res.Bounds, res.DPI, want)
		}
		assertInsideWorkArea(t, res.Bounds, leftMon.WorkArea)
	})

	t.Run("restores_maximized_with_preserved_normal_bounds_on_left_monitor", func(t *testing.T) {
		saved := &WindowPlacement{Left: -1800, Top: 100, Width: 1400, Height: 900, DPI: 144, Maximized: true}
		res := resolveWindowPlacement(saved, dual)
		if !res.UsedSaved || !res.Maximized {
			t.Fatalf("expected maximized restoration, got %+v", res)
		}
		want := Rect{-1800, 100, -400, 1000}
		if res.Bounds != want {
			t.Fatalf("normal bounds altered: got %+v, want %+v", res.Bounds, want)
		}
		assertInsideWorkArea(t, res.Bounds, leftMon.WorkArea)
	})

	t.Run("unplugged_left_high_dpi_monitor_reopens_inside_primary_work_area", func(t *testing.T) {
		saved := &WindowPlacement{Left: -2100, Top: 140, Width: 1500, Height: 980, DPI: 144, Maximized: false}
		// Left monitor unplugged; only rightPrimary remains.
		res := resolveWindowPlacement(saved, []MonitorInfo{rightPrimary})
		assertInsideWorkArea(t, res.Bounds, rightPrimary.WorkArea)
		// 1500x980 @ 144 DPI -> 1000x653 @ 96 DPI, centered inside primary work area.
		if res.Bounds.Width() != 1000 || res.Bounds.Height() != 653 {
			t.Fatalf("expected DPI-scaled 1000x653 on primary, got %dx%d (%+v)", res.Bounds.Width(), res.Bounds.Height(), res.Bounds)
		}
		if res.DPI != 96 {
			t.Fatalf("expected target DPI 96, got %d", res.DPI)
		}
	})

	t.Run("unplugged_right_monitor_reopens_inside_surviving_primary", func(t *testing.T) {
		saved := &WindowPlacement{Left: 2100, Top: 120, Width: 1200, Height: 800, DPI: 96, Maximized: false}
		res := resolveWindowPlacement(saved, []MonitorInfo{rightPrimary})
		assertInsideWorkArea(t, res.Bounds, rightPrimary.WorkArea)
		if res.Bounds.Width() != 1200 || res.Bounds.Height() != 800 {
			t.Fatalf("expected preserved 1200x800 centered on primary, got %+v", res.Bounds)
		}
	})

	t.Run("top_negative_y_monitor_preserved_and_clamped_above_taskbar", func(t *testing.T) {
		topMon := MonitorInfo{WorkArea: Rect{0, -1080, 1920, -40}, DPI: 96, Primary: false}
		saved := &WindowPlacement{Left: 200, Top: -900, Width: 1100, Height: 900, DPI: 96}
		// Bottom would be 0, which overlaps bottom taskbar [-40, 0]; must clamp inside [-1080, -40].
		res := resolveWindowPlacement(saved, []MonitorInfo{topMon, rightPrimary})
		assertInsideWorkArea(t, res.Bounds, topMon.WorkArea)
		if res.Bounds.Bottom > topMon.WorkArea.Bottom {
			t.Fatalf("window overlapped taskbar: %+v", res.Bounds)
		}
	})
}

func TestResolveWindowPlacementDPIScalingChanges(t *testing.T) {
	t.Run("scale_up_100_to_150_percent", func(t *testing.T) {
		saved := &WindowPlacement{Left: 100, Top: 80, Width: 1000, Height: 700, DPI: 96}
		mon150 := MonitorInfo{WorkArea: Rect{0, 0, 2560, 1380}, DPI: 144, Primary: true}
		res := resolveWindowPlacement(saved, []MonitorInfo{mon150})
		assertInsideWorkArea(t, res.Bounds, mon150.WorkArea)
		if res.Bounds.Width() != 1500 || res.Bounds.Height() != 1050 {
			t.Fatalf("expected 1500x1050 after 100%%->150%% scale, got %dx%d", res.Bounds.Width(), res.Bounds.Height())
		}
	})

	t.Run("scale_up_100_to_200_percent_clamped_to_1080p_work_area", func(t *testing.T) {
		saved := &WindowPlacement{Left: 100, Top: 80, Width: 1100, Height: 750, DPI: 96}
		// 1080p at 200% with 80px bottom taskbar: 2200x1500 exceeds 1920x1000, must clamp cleanly.
		mon200 := MonitorInfo{WorkArea: Rect{0, 0, 1920, 1000}, DPI: 192, Primary: true}
		res := resolveWindowPlacement(saved, []MonitorInfo{mon200})
		assertInsideWorkArea(t, res.Bounds, mon200.WorkArea)
		if res.Bounds.Left != 0 || res.Bounds.Top != 0 || res.Bounds.Width() != 1920 || res.Bounds.Height() != 1000 {
			t.Fatalf("expected full work-area fit on 1080p@200%%, got %+v", res.Bounds)
		}
	})

	t.Run("scale_down_200_to_125_percent", func(t *testing.T) {
		saved := &WindowPlacement{Left: 200, Top: 120, Width: 2000, Height: 1400, DPI: 192}
		mon125 := MonitorInfo{WorkArea: Rect{0, 0, 1920, 1030}, DPI: 120, Primary: true}
		res := resolveWindowPlacement(saved, []MonitorInfo{mon125})
		assertInsideWorkArea(t, res.Bounds, mon125.WorkArea)
		// 2000 * 120 / 192 = 1250; 1400 * 120 / 192 = 875.
		if res.Bounds.Width() != 1250 || res.Bounds.Height() != 875 {
			t.Fatalf("expected 1250x875 after 200%%->125%% scale, got %dx%d", res.Bounds.Width(), res.Bounds.Height())
		}
	})
}

func TestResolveWindowPlacementCorruptedAndOutOfBoundsHistory(t *testing.T) {
	primary := MonitorInfo{WorkArea: Rect{0, 0, 1920, 1040}, DPI: 96, Primary: true}
	corrupted := []struct {
		name  string
		saved *WindowPlacement
	}{
		{"zero_size", &WindowPlacement{Left: 100, Top: 100, Width: 0, Height: 0}},
		{"negative_size", &WindowPlacement{Left: 100, Top: 100, Width: -800, Height: -600}},
		{"minimized_sentinel_coords", &WindowPlacement{Left: -32000, Top: -32000, Width: 160, Height: 28}},
		{"huge_corrupted_coords", &WindowPlacement{Left: 999999, Top: -999999, Width: 1200, Height: 800, Maximized: true}},
		{"huge_corrupted_span", &WindowPlacement{Left: 50, Top: 50, Width: 99999, Height: 99999}},
	}
	for _, tc := range corrupted {
		t.Run(tc.name, func(t *testing.T) {
			res := resolveWindowPlacement(tc.saved, []MonitorInfo{primary})
			if res.UsedSaved || res.Maximized {
				t.Fatalf("corrupted placement %q must fall back to default non-maximized: %+v", tc.name, res)
			}
			assertInsideWorkArea(t, res.Bounds, primary.WorkArea)
		})
	}

	t.Run("title_bar_above_top_edge_clamped_back_into_work_area", func(t *testing.T) {
		saved := &WindowPlacement{Left: 200, Top: -120, Width: 1000, Height: 700, DPI: 96}
		res := resolveWindowPlacement(saved, []MonitorInfo{primary})
		assertInsideWorkArea(t, res.Bounds, primary.WorkArea)
		if res.Bounds.Top != primary.WorkArea.Top {
			t.Fatalf("expected title bar clamped to top edge %d, got %d", primary.WorkArea.Top, res.Bounds.Top)
		}
	})

	t.Run("empty_monitor_list_uses_safe_fallback", func(t *testing.T) {
		res := resolveWindowPlacement(&WindowPlacement{Left: 10, Top: 10, Width: 900, Height: 600, DPI: 96}, nil)
		if !res.Bounds.Valid() {
			t.Fatalf("expected valid fallback bounds, got %+v", res.Bounds)
		}
	})
}

func TestWindowPlacementPersistenceMinimalAndIsolatedFromSettings(t *testing.T) {
	a := testApp(t)
	if _, ok := a.loadWindowPlacement(); ok {
		t.Fatal("fresh database must not have saved window placement")
	}

	want := WindowPlacement{Left: -1600, Top: 120, Width: 1280, Height: 820, DPI: 144, Maximized: true}
	if err := a.saveWindowPlacement(want); err != nil {
		t.Fatalf("saveWindowPlacement failed: %v", err)
	}
	got, ok := a.loadWindowPlacement()
	if !ok || got == nil || *got != want {
		t.Fatalf("loaded placement mismatch: got=%+v ok=%v, want=%+v", got, ok, want)
	}

	// Changing general settings must not wipe or expose window placement.
	s := a.settings()
	s.Theme = "dark"
	if err := a.configureGeneral(s); err != nil {
		t.Fatal(err)
	}
	gotAfter, ok := a.loadWindowPlacement()
	if !ok || *gotAfter != want {
		t.Fatalf("configureGeneral corrupted window placement: got=%+v ok=%v", gotAfter, ok)
	}

	stateBytes, err := json.Marshal(a.state())
	if err != nil {
		t.Fatal(err)
	}
	if string(stateBytes) == "" {
		t.Fatal("empty state")
	}
	// Ensure window placement is not leaked into frontend Settings JSON.
	var decoded struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(stateBytes, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"left", "top", "width", "height", "dpi", "maximized", "window"} {
		if _, exists := decoded.Config[forbidden]; exists {
			t.Fatalf("window placement key %q must not be exposed in Settings API", forbidden)
		}
	}
}

func TestFitSuggestedDPIRect(t *testing.T) {
	t.Run("preserves_already_valid_suggestion_without_rescaling", func(t *testing.T) {
		work := Rect{Left: 0, Top: 0, Right: 1920, Bottom: 1040}
		suggested := Rect{Left: 180, Top: 90, Right: 1480, Bottom: 910}
		got := fitSuggestedDPIRect(suggested, work)
		if got != suggested {
			t.Fatalf("already-valid suggestion was modified: got %+v, want %+v", got, suggested)
		}
	})

	t.Run("preserves_already_valid_suggestion_on_negative_coord_monitor", func(t *testing.T) {
		work := Rect{Left: -1920, Top: 0, Right: 0, Bottom: 1040}
		suggested := Rect{Left: -1600, Top: 120, Right: -400, Bottom: 880}
		got := fitSuggestedDPIRect(suggested, work)
		if got != suggested {
			t.Fatalf("already-valid negative-coord suggestion was modified: got %+v, want %+v", got, suggested)
		}
	})

	t.Run("clamps_oversized_suggestion_on_smaller_newly_scaled_display", func(t *testing.T) {
		// e.g. 1080p display switched to 200% or smaller laptop display with bottom taskbar.
		work := Rect{Left: 0, Top: 0, Right: 1366, Bottom: 728}
		suggested := Rect{Left: 100, Top: 60, Right: 1900, Bottom: 1260}
		got := fitSuggestedDPIRect(suggested, work)
		assertInsideWorkArea(t, got, work)
		if got != work {
			t.Fatalf("expected oversized suggestion clamped to work area %+v, got %+v", work, got)
		}
	})

	t.Run("pulls_offscreen_title_bar_and_controls_back_into_negative_work_area_without_rescaling", func(t *testing.T) {
		work := Rect{Left: -1280, Top: 0, Right: 0, Bottom: 680}
		// 900x580 fits in 1280x680, but title bar is above top (-80) and left edge is offscreen (-1420).
		suggested := Rect{Left: -1420, Top: -80, Right: -520, Bottom: 500}
		got := fitSuggestedDPIRect(suggested, work)
		assertInsideWorkArea(t, got, work)
		want := Rect{Left: -1280, Top: 0, Right: -380, Bottom: 580}
		if got != want {
			t.Fatalf("unexpected fitted negative-coord rect: got %+v, want %+v", got, want)
		}
		if got.Width() != suggested.Width() || got.Height() != suggested.Height() {
			t.Fatalf("must not double-scale fitting dimensions: got %dx%d, want %dx%d",
				got.Width(), got.Height(), suggested.Width(), suggested.Height())
		}
	})

	t.Run("pulls_completely_outside_suggestion_into_destination_work_area", func(t *testing.T) {
		work := Rect{Left: 0, Top: 0, Right: 1280, Bottom: 680}
		suggested := Rect{Left: 1600, Top: 900, Right: 2500, Bottom: 1460}
		got := fitSuggestedDPIRect(suggested, work)
		assertInsideWorkArea(t, got, work)
		want := Rect{Left: 380, Top: 120, Right: 1280, Bottom: 680}
		if got != want {
			t.Fatalf("unexpected fitted rect: got %+v, want %+v", got, want)
		}
	})
}
