//go:build !darwin

package perms

// Request has nothing to ask for on this OS (the checklist tells the person what to allow).
func Request() {}
