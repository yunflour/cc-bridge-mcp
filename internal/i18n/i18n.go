package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed locales/*.json ui_locales/*.json
var localeFS embed.FS

// LangInfo describes a supported UI/application language.
type LangInfo struct {
	Code       string `json:"code"`
	HTMLTag    string `json:"htmlTag"`
	NativeName string `json:"nativeName"`
}

// SupportedLanguages lists all built-in languages in display order.
// Adding a new language only requires adding an entry here and corresponding
// JSON files under locales/ and ui_locales/.
var SupportedLanguages = []LangInfo{
	{Code: "zh", HTMLTag: "zh-CN", NativeName: "简体中文"},
	{Code: "en", HTMLTag: "en", NativeName: "English"},
	{Code: "ja", HTMLTag: "ja", NativeName: "日本語"},
	{Code: "ko", HTMLTag: "ko", NativeName: "한국어"},
	{Code: "fr", HTMLTag: "fr", NativeName: "Français"},
	{Code: "de", HTMLTag: "de", NativeName: "Deutsch"},
	{Code: "es", HTMLTag: "es", NativeName: "Español"},
}

var (
	supportedByCode map[string]LangInfo
	catalogs        map[string]map[string]string
	uiCatalogs      map[string]map[string]string

	cfgMu          sync.RWMutex
	configuredLang = "auto"
)

func init() {
	supportedByCode = make(map[string]LangInfo, len(SupportedLanguages))
	for _, info := range SupportedLanguages {
		supportedByCode[info.Code] = info
	}
	catalogs = loadEmbedDir("locales")
	uiCatalogs = loadEmbedDir("ui_locales")
}

func loadEmbedDir(dir string) map[string]map[string]string {
	out := make(map[string]map[string]string)
	entries, err := localeFS.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		code := strings.TrimSuffix(entry.Name(), ".json")
		raw, err := localeFS.ReadFile(dir + "/" + entry.Name())
		if err != nil {
			continue
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		out[code] = m
	}
	return out
}

// Languages returns a copy of the supported languages list.
func Languages() []LangInfo {
	cp := make([]LangInfo, len(SupportedLanguages))
	copy(cp, SupportedLanguages)
	return cp
}

// SupportedCodes returns the list of supported language codes (excluding "auto").
func SupportedCodes() []string {
	codes := make([]string, len(SupportedLanguages))
	for i, info := range SupportedLanguages {
		codes[i] = info.Code
	}
	return codes
}

// HTMLTag returns the BCP-47 HTML lang attribute value for a canonical language code.
func HTMLTag(lang string) string {
	if info, ok := supportedByCode[lang]; ok {
		return info.HTMLTag
	}
	return "en"
}

// Normalize maps a POSIX locale (e.g. "zh_CN.UTF-8", "en_US.UTF-8", "C") or BCP-47 tag
// (e.g. "zh-Hans", "ja-JP", "ko-KR") to a supported canonical language code, or "" if unknown.
func Normalize(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, ".@"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.ReplaceAll(s, "_", "-")
	if s == "c" || s == "posix" {
		return "en"
	}
	if _, ok := supportedByCode[s]; ok {
		return s
	}
	if primary, _, ok := strings.Cut(s, "-"); ok {
		if _, exists := supportedByCode[primary]; exists {
			return primary
		}
	}
	switch s {
	case "chinese":
		return "zh"
	case "english":
		return "en"
	case "jp", "japanese":
		return "ja"
	case "kr", "korean":
		return "ko"
	case "french":
		return "fr"
	case "german":
		return "de"
	case "spanish":
		return "es"
	}
	return ""
}

// IsValidSetting reports whether val is "auto" or normalizes to a supported language.
func IsValidSetting(val string) bool {
	s := strings.TrimSpace(strings.ToLower(val))
	return s == "auto" || Normalize(s) != ""
}

// NormalizeSetting normalizes a user-configured UI_LANGUAGE value ("auto" or canonical code).
// Returns "" if invalid.
func NormalizeSetting(val string) string {
	s := strings.TrimSpace(strings.ToLower(val))
	if s == "" || s == "auto" {
		return "auto"
	}
	return Normalize(s)
}

// DetectSystemLang detects the system language from POSIX locale environment variables
// (LC_ALL > LC_MESSAGES > LANG > LANGUAGE) and, when none are set, the OS UI language.
// Chinese environments resolve to "zh"; other supported locales resolve to their language;
// any unsupported or unset non-Chinese environment falls back to "en".
func DetectSystemLang() string {
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			if norm := Normalize(v); norm != "" {
				return norm
			}
			return "en"
		}
	}
	if v := strings.TrimSpace(os.Getenv("LANGUAGE")); v != "" {
		for _, part := range strings.Split(v, ":") {
			if norm := Normalize(part); norm != "" {
				return norm
			}
		}
		return "en"
	}
	if osLang := detectOSSystemLang(); osLang != "" {
		if norm := Normalize(osLang); norm != "" {
			return norm
		}
	}
	return "en"
}

// ParseAcceptLanguage returns the highest-priority supported language from an HTTP Accept-Language header.
func ParseAcceptLanguage(header string) string {
	header = strings.TrimSpace(header)
	if header == "" {
		return ""
	}
	type candidate struct {
		lang string
		q    float64
		idx  int
	}
	var cands []candidate
	for i, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tag := part
		q := 1.0
		if semi := strings.IndexByte(part, ';'); semi >= 0 {
			tag = strings.TrimSpace(part[:semi])
			for _, param := range strings.Split(part[semi+1:], ";") {
				param = strings.TrimSpace(param)
				if strings.HasPrefix(strings.ToLower(param), "q=") {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64); err == nil {
						q = parsed
					}
				}
			}
		}
		if q <= 0 {
			continue
		}
		if norm := Normalize(tag); norm != "" {
			cands = append(cands, candidate{lang: norm, q: q, idx: i})
		}
	}
	if len(cands) == 0 {
		return ""
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].q != cands[j].q {
			return cands[i].q > cands[j].q
		}
		return cands[i].idx < cands[j].idx
	})
	return cands[0].lang
}

// Resolve determines the effective language given a configured setting ("auto" or code),
// an optional browser cookie override, and an optional HTTP Accept-Language header.
func Resolve(configured, cookieLang, acceptLang string) string {
	cfg := strings.TrimSpace(strings.ToLower(configured))
	if cfg != "" && cfg != "auto" {
		if norm := Normalize(cfg); norm != "" {
			return norm
		}
		return "en"
	}
	if ck := strings.TrimSpace(strings.ToLower(cookieLang)); ck != "" && ck != "auto" {
		if norm := Normalize(ck); norm != "" {
			return norm
		}
	}
	if al := ParseAcceptLanguage(acceptLang); al != "" {
		return al
	}
	return DetectSystemLang()
}

// ResolveRequest determines the effective language for an HTTP request.
func ResolveRequest(configured string, r *http.Request) string {
	if r == nil {
		return Resolve(configured, "", "")
	}
	if q := strings.TrimSpace(r.URL.Query().Get("lang")); q != "" {
		if strings.EqualFold(q, "auto") {
			return Resolve("auto", "", r.Header.Get("Accept-Language"))
		}
		if norm := Normalize(q); norm != "" {
			return norm
		}
	}
	cookieVal := ""
	if c, err := r.Cookie("lmcp_lang"); err == nil && c != nil {
		cookieVal = c.Value
	}
	return Resolve(configured, cookieVal, r.Header.Get("Accept-Language"))
}

// SetDefault updates the process-wide configured UI language ("auto" or a language code).
func SetDefault(configured string) {
	norm := NormalizeSetting(configured)
	if norm == "" {
		norm = "auto"
	}
	cfgMu.Lock()
	configuredLang = norm
	cfgMu.Unlock()
}

// Configured returns the raw process-wide configured language setting ("auto" or a code).
func Configured() string {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return configuredLang
}

// Default returns the active resolved language for non-HTTP contexts (tray, CLI, background tasks).
func Default() string {
	return Resolve(Configured(), "", "")
}

// T translates key using the active default language.
func T(key string, args ...any) string {
	return TLang(Default(), key, args...)
}

// TLang translates key using the specified language, falling back to English, then Chinese, then key.
func TLang(lang, key string, args ...any) string {
	norm := Normalize(lang)
	if norm == "" {
		norm = "en"
	}
	msg := ""
	if cat, ok := catalogs[norm]; ok {
		msg = cat[key]
	}
	if msg == "" && norm != "en" {
		if enCat, ok := catalogs["en"]; ok {
			msg = enCat[key]
		}
	}
	if msg == "" && norm != "zh" {
		if zhCat, ok := catalogs["zh"]; ok {
			msg = zhCat[key]
		}
	}
	if msg == "" {
		msg = key
	}
	if len(args) > 0 {
		return fmt.Sprintf(msg, args...)
	}
	return msg
}

// UIDict returns the Admin Console UI translation map for lang.
// For "zh" (the source template language), it returns an empty map.
// For other languages, it merges the English base catalog with the target language overlay
// so any untranslated string cleanly falls back to English rather than Chinese.
func UIDict(lang string) map[string]string {
	norm := Normalize(lang)
	if norm == "" {
		norm = "en"
	}
	if norm == "zh" {
		return map[string]string{}
	}
	out := make(map[string]string, len(uiCatalogs["en"]))
	for k, v := range uiCatalogs["en"] {
		out[k] = v
	}
	if norm != "en" {
		for k, v := range uiCatalogs[norm] {
			if v != "" {
				out[k] = v
			}
		}
	}
	return out
}

// InitPayload builds the JSON-serializable i18n bootstrap payload for the Admin Console.
func InitPayload(configured, resolved string) map[string]any {
	norm := Normalize(resolved)
	if norm == "" {
		norm = "en"
	}
	cfg := NormalizeSetting(configured)
	if cfg == "" {
		cfg = "auto"
	}
	return map[string]any{
		"lang":       norm,
		"configured": cfg,
		"htmlTag":    HTMLTag(norm),
		"languages":  Languages(),
		"dict":       UIDict(norm),
	}
}
