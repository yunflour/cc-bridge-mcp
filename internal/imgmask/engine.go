package imgmask

// current returns the native system OCR engine (WinRT OCR on Windows, Vision via osascript on macOS, Tesseract on Linux).
func current() Engine {
	return system()
}