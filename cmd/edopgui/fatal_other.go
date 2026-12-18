//go:build !windows

package main

import "log"

func fatalError(format string, args ...any) {
	log.Fatalf(format, args...)
}
