//go:build windows

package main

import "os"

func terminate(p *os.Process) error { return p.Kill() }
func runtimeIsUnix() bool           { return false }
