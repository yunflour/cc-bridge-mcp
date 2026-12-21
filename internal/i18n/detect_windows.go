//go:build windows

package i18n

import "syscall"

var (
	i18nKernel32                   = syscall.NewLazyDLL("kernel32.dll")
	procGetUserDefaultUILanguage   = i18nKernel32.NewProc("GetUserDefaultUILanguage")
)

// detectOSSystemLang reads the Windows user UI language (zero CGo).
func detectOSSystemLang() string {
	if err := procGetUserDefaultUILanguage.Find(); err != nil {
		return ""
	}
	langID, _, _ := procGetUserDefaultUILanguage.Call()
	primary := uint16(langID) & 0x03FF
	switch primary {
	case 0x04: // LANG_CHINESE
		return "zh"
	case 0x09: // LANG_ENGLISH
		return "en"
	case 0x11: // LANG_JAPANESE
		return "ja"
	case 0x12: // LANG_KOREAN
		return "ko"
	case 0x0C: // LANG_FRENCH
		return "fr"
	case 0x07: // LANG_GERMAN
		return "de"
	case 0x0A: // LANG_SPANISH
		return "es"
	default:
		return "en"
	}
}
