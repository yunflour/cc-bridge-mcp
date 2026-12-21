//go:build !darwin

package main

func detectShowDockIcon(_ bool) bool {
	return false
}
