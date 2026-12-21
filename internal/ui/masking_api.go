package ui

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/masking"
	"github.com/x500x/local-mcp-go/internal/redact"
)

type maskingCategoryDTO struct {
	ID    string   `json:"id"`
	Kinds []string `json:"kinds"`
	On    bool     `json:"on"`
}

func maskingCategoriesDTO() []maskingCategoryDTO {
	out := make([]maskingCategoryDTO, 0, len(redact.Categories))
	for _, c := range redact.Categories {
		out = append(out, maskingCategoryDTO{ID: c.ID, Kinds: c.Kinds, On: c.On})
	}
	return out
}

func (u *Router) maskingStatePayload() map[string]any {
	if u.masking == nil {
		return map[string]any{
			"ok":          true,
			"wanted":      false,
			"settings":    masking.Settings{},
			"categories":  maskingCategoriesDTO(),
			"imageEngine": "",
			"summary":     masking.Summary{Kinds: []masking.KindCount{}},
			"records":     []masking.Record{},
		}
	}
	st := u.masking.Settings()
	recs := u.masking.Records(100)
	if recs == nil {
		recs = []masking.Record{}
	}
	return map[string]any{
		"ok":          true,
		"wanted":      st.Wanted(),
		"settings":    st,
		"categories":  maskingCategoriesDTO(),
		"imageEngine": u.masking.ImageEngine(),
		"summary":     u.masking.Summary(),
		"records":     recs,
	}
}

func (u *Router) handleMaskingAPI(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	if !strings.HasPrefix(p, "/api/ui/masking/") {
		return false
	}
	if u.masking == nil {
		core.SendJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "masking manager not initialized"}, nil)
		return true
	}

	switch {
	case r.Method == http.MethodGet && p == "/api/ui/masking/state":
		core.SendJSON(w, http.StatusOK, u.maskingStatePayload(), nil)
		return true

	case r.Method == http.MethodPost && p == "/api/ui/masking/settings":
		var body struct {
			Redact             *bool              `json:"redact"`
			RedactShape        *bool              `json:"redactShape"`
			RedactPersonal     *bool              `json:"redactPersonal"`
			RedactKinds        *map[string]bool   `json:"redactKinds"`
			RedactWords        *[]string          `json:"redactWords"`
			RedactWordsAnyCase *bool              `json:"redactWordsAnyCase"`
			RedactWordsWhole   *bool              `json:"redactWordsWhole"`
			RedactRules        *[]redact.Rule     `json:"redactRules"`
			RedactActions      *map[string]string `json:"redactActions"`
			RedactAllow        *[]string          `json:"redactAllow"`
			RedactImagesOff    *bool              `json:"redactImagesOff"`
			RedactImagesStrict *bool              `json:"redactImagesStrict"`
		}
		if err := readJSONBody(r, &body); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return true
		}
		_, err := u.masking.Update(func(st *masking.Settings) error {
			if body.Redact != nil {
				st.Redact = *body.Redact
			}
			if body.RedactShape != nil {
				st.RedactShape = *body.RedactShape
			}
			if body.RedactPersonal != nil {
				st.RedactPersonal = *body.RedactPersonal
			}
			if body.RedactKinds != nil {
				st.RedactKinds = *body.RedactKinds
			}
			if body.RedactWords != nil {
				st.RedactWords = *body.RedactWords
			}
			if body.RedactWordsAnyCase != nil {
				st.RedactWordsAnyCase = *body.RedactWordsAnyCase
			}
			if body.RedactWordsWhole != nil {
				st.RedactWordsWhole = *body.RedactWordsWhole
			}
			if body.RedactRules != nil {
				st.RedactRules = *body.RedactRules
			}
			if body.RedactActions != nil {
				st.RedactActions = *body.RedactActions
			}
			if body.RedactAllow != nil {
				st.RedactAllow = *body.RedactAllow
			}
			if body.RedactImagesOff != nil {
				st.RedactImagesOff = *body.RedactImagesOff
			}
			if body.RedactImagesStrict != nil {
				st.RedactImagesStrict = *body.RedactImagesStrict
			}
			return nil
		})
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return true
		}
		resp := u.maskingStatePayload()
		resp["savedAt"] = time.Now().Format(time.RFC3339)
		core.SendJSON(w, http.StatusOK, resp, nil)
		return true

	case r.Method == http.MethodPost && p == "/api/ui/masking/preview":
		var body struct {
			Text string `json:"text"`
		}
		if err := readJSONBody(r, &body); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return true
		}
		const maxPreview = 64 << 10
		if len(body.Text) > maxPreview {
			body.Text = body.Text[:maxPreview]
		}
		out, hits, off := u.masking.Preview(body.Text)
		if hits == nil {
			hits = []masking.Hit{}
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"text": out,
			"hits": hits,
			"off":  off,
		}, nil)
		return true

	case r.Method == http.MethodGet && p == "/api/ui/masking/export":
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"text": masking.ExportText(u.masking.Settings()),
			"set":  masking.Export(u.masking.Settings()),
		}, nil)
		return true

	case r.Method == http.MethodPost && p == "/api/ui/masking/import":
		var body struct {
			Text string `json:"text"`
		}
		if err := readJSONBody(r, &body); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return true
		}
		if _, err := u.masking.ImportSet([]byte(body.Text)); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return true
		}
		resp := u.maskingStatePayload()
		resp["savedAt"] = time.Now().Format(time.RFC3339)
		core.SendJSON(w, http.StatusOK, resp, nil)
		return true

	case r.Method == http.MethodPost && p == "/api/ui/masking/clear":
		u.masking.ClearRecords()
		core.SendJSON(w, http.StatusOK, u.maskingStatePayload(), nil)
		return true

	case r.Method == http.MethodPost && p == "/api/ui/masking/allow":
		var body struct {
			Placeholder string `json:"p"`
		}
		if err := readJSONBody(r, &body); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return true
		}
		if _, err := u.masking.AllowPlaceholder(body.Placeholder); err != nil {
			core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()}, nil)
			return true
		}
		resp := u.maskingStatePayload()
		resp["savedAt"] = time.Now().Format(time.RFC3339)
		core.SendJSON(w, http.StatusOK, resp, nil)
		return true

	case r.Method == http.MethodGet && p == "/api/ui/masking/value":
		ph := strings.TrimSpace(r.URL.Query().Get("p"))
		if ph == "" {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing p"}, nil)
			return true
		}
		val, ok := u.masking.Value(ph)
		if !ok {
			core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "placeholder not found in memory"}, nil)
			return true
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "p": ph, "value": val}, nil)
		return true

	case r.Method == http.MethodGet && p == "/api/ui/masking/records":
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		}
		recs := u.masking.Records(limit)
		if recs == nil {
			recs = []masking.Record{}
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"summary": u.masking.Summary(),
			"records": recs,
		}, nil)
		return true
	}
	return false
}
