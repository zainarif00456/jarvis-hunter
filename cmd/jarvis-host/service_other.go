//go:build !windows

package main

func runAsWindowsService(args []string) int { return 2 }
