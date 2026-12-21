package i18n

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"zh", "zh"},
		{"zh_CN.UTF-8", "zh"},
		{"zh-Hans-CN", "zh"},
		{"zh_TW.UTF-8", "zh"},
		{"en_US.UTF-8", "en"},
		{"en-GB", "en"},
		{"C", "en"},
		{"POSIX", "en"},
		{"C.UTF-8", "en"},
		{"ja_JP.UTF-8", "ja"},
		{"ko_KR.UTF-8", "ko"},
		{"fr_FR.UTF-8", "fr"},
		{"de_DE@euro", "de"},
		{"es-MX", "es"},
		{"ru_RU.UTF-8", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := Normalize(tc.in); got != tc.want {
			t.Errorf("Normalize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDetectSystemLangEnv(t *testing.T) {
	clearLocaleEnv := func(t *testing.T) {
		t.Helper()
		t.Setenv("LC_ALL", "")
		t.Setenv("LC_MESSAGES", "")
		t.Setenv("LANG", "")
		t.Setenv("LANGUAGE", "")
	}

	t.Run("Chinese LANG stays zh", func(t *testing.T) {
		clearLocaleEnv(t)
		t.Setenv("LANG", "zh_CN.UTF-8")
		if got := DetectSystemLang(); got != "zh" {
			t.Fatalf("got %q, want zh", got)
		}
	})

	t.Run("English LANG resolves to en", func(t *testing.T) {
		clearLocaleEnv(t)
		t.Setenv("LANG", "en_US.UTF-8")
		if got := DetectSystemLang(); got != "en" {
			t.Fatalf("got %q, want en", got)
		}
	})

	t.Run("Unsupported non-Chinese LANG falls back to en", func(t *testing.T) {
		clearLocaleEnv(t)
		t.Setenv("LANG", "ru_RU.UTF-8")
		if got := DetectSystemLang(); got != "en" {
			t.Fatalf("got %q, want en", got)
		}
	})

	t.Run("POSIX C falls back to en", func(t *testing.T) {
		clearLocaleEnv(t)
		t.Setenv("LANG", "C")
		if got := DetectSystemLang(); got != "en" {
			t.Fatalf("got %q, want en", got)
		}
	})

	t.Run("LC_ALL overrides LC_MESSAGES and LANG", func(t *testing.T) {
		clearLocaleEnv(t)
		t.Setenv("LANG", "zh_CN.UTF-8")
		t.Setenv("LC_MESSAGES", "ja_JP.UTF-8")
		t.Setenv("LC_ALL", "fr_FR.UTF-8")
		if got := DetectSystemLang(); got != "fr" {
			t.Fatalf("got %q, want fr", got)
		}
	})

	t.Run("LC_MESSAGES overrides LANG", func(t *testing.T) {
		clearLocaleEnv(t)
		t.Setenv("LANG", "zh_CN.UTF-8")
		t.Setenv("LC_MESSAGES", "ko_KR.UTF-8")
		if got := DetectSystemLang(); got != "ko" {
			t.Fatalf("got %q, want ko", got)
		}
	})

	t.Run("LANGUAGE colon list picks first supported", func(t *testing.T) {
		clearLocaleEnv(t)
		t.Setenv("LANGUAGE", "ru:de_DE:en")
		if got := DetectSystemLang(); got != "de" {
			t.Fatalf("got %q, want de", got)
		}
	})
}

func TestParseAcceptLanguage(t *testing.T) {
	cases := []struct {
		header string
		want   string
	}{
		{"", ""},
		{"zh-CN,zh;q=0.9,en;q=0.8", "zh"},
		{"en-US,en;q=0.9,zh-CN;q=0.8", "en"},
		{"ru-RU;q=0.9,ja-JP;q=0.7,en;q=0.5", "ja"},
		{"fr;q=0.4,de-DE;q=0.9", "de"},
		{"es-ES;q=0,ko-KR;q=0.6", "ko"},
		{"ru,uk", ""},
	}
	for _, tc := range cases {
		if got := ParseAcceptLanguage(tc.header); got != tc.want {
			t.Errorf("ParseAcceptLanguage(%q) = %q, want %q", tc.header, got, tc.want)
		}
	}
}

func TestResolveRequestPrecedence(t *testing.T) {
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "")
	t.Setenv("LANGUAGE", "")

	req := httptest.NewRequest(http.MethodGet, "/admin?lang=ja", nil)
	req.AddCookie(&http.Cookie{Name: "lmcp_lang", Value: "fr"})
	req.Header.Set("Accept-Language", "de-DE,de;q=0.9")

	// Query param wins over everything
	if got := ResolveRequest("es", req); got != "ja" {
		t.Fatalf("query param should win: got %q, want ja", got)
	}

	// Configured non-auto wins over cookie and Accept-Language
	reqNoQuery := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqNoQuery.AddCookie(&http.Cookie{Name: "lmcp_lang", Value: "fr"})
	reqNoQuery.Header.Set("Accept-Language", "de-DE,de;q=0.9")
	if got := ResolveRequest("es", reqNoQuery); got != "es" {
		t.Fatalf("configured should win over cookie/header: got %q, want es", got)
	}

	// Under auto, cookie wins over Accept-Language
	if got := ResolveRequest("auto", reqNoQuery); got != "fr" {
		t.Fatalf("cookie should win under auto: got %q, want fr", got)
	}

	// Under auto with no cookie, Accept-Language wins over system
	reqHeaderOnly := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqHeaderOnly.Header.Set("Accept-Language", "de-DE,de;q=0.9")
	if got := ResolveRequest("auto", reqHeaderOnly); got != "de" {
		t.Fatalf("Accept-Language should win over system: got %q, want de", got)
	}

	// Under auto with no cookie and no header, system locale applies
	reqBare := httptest.NewRequest(http.MethodGet, "/admin", nil)
	if got := ResolveRequest("auto", reqBare); got != "zh" {
		t.Fatalf("system locale should apply: got %q, want zh", got)
	}
}

func TestCatalogCompletenessAndFallback(t *testing.T) {
	zhCat := catalogs["zh"]
	if len(zhCat) == 0 {
		t.Fatal("locales/zh.json is empty or failed to load")
	}

	for _, info := range SupportedLanguages {
		cat, ok := catalogs[info.Code]
		if !ok || len(cat) == 0 {
			t.Fatalf("missing backend catalog for %q", info.Code)
		}
		for key := range zhCat {
			if val, exists := cat[key]; !exists || val == "" {
				t.Errorf("locales/%s.json missing or empty key %q", info.Code, key)
			}
		}
	}

	// Unknown key returns key itself
	if got := TLang("en", "nonexistent.key"); got != "nonexistent.key" {
		t.Errorf("unknown key = %q, want key itself", got)
	}

	// UIDict checks
	if len(UIDict("zh")) != 0 {
		t.Errorf("UIDict(zh) should be empty, got %d entries", len(UIDict("zh")))
	}
	enUI := UIDict("en")
	if len(enUI) < 100 {
		t.Fatalf("UIDict(en) unexpectedly small: %d entries", len(enUI))
	}
	jaUI := UIDict("ja")
	if len(jaUI) < len(enUI) {
		t.Errorf("UIDict(ja) should inherit all en fallback keys: got %d < %d", len(jaUI), len(enUI))
	}
	if jaUI["控制台"] == enUI["控制台"] {
		t.Errorf("UIDict(ja) should override '控制台', got %q", jaUI["控制台"])
	}
}
