//go:build !windows

package i18n

func detectOSSystemLang() string {
	return ""
}
