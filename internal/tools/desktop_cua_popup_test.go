package tools

import "testing"

func TestChromiumPopupMenuCompatDetectionAndClear(t *testing.T) {
	nodesWithMenu := []any{
		map[string]any{"className": "Chrome_WidgetWin_1", "controlType": "ControlType.Window"},
		map[string]any{"controlType": "ControlType.MenuItem", "name": "Copy"},
	}
	prof := detectWindowProfile("chrome", "Chrome_WidgetWin_1", nodesWithMenu)
	if prof == nil || !prof.PopupMenuActive || prof.PopupMenuHint == "" {
		t.Fatalf("expected PopupMenuActive=true for Chromium MenuItem, got %+v", prof)
	}
	if !isWindowPopupMenuRemembered("chrome") {
		t.Fatalf("expected popup menu state remembered for chrome")
	}

	nodesWithoutMenu := []any{
		map[string]any{"className": "Chrome_WidgetWin_1", "controlType": "ControlType.Document"},
	}
	prof2 := detectWindowProfile("chrome", "Chrome_WidgetWin_1", nodesWithoutMenu)
	if prof2 != nil && prof2.PopupMenuActive {
		t.Fatalf("expected PopupMenuActive cleared after menu closes, got %+v", prof2)
	}
	if isWindowPopupMenuRemembered("chrome") {
		t.Fatalf("expected remembered popup menu state cleared for chrome")
	}
}
