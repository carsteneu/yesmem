//go:build !linux

package mcp

// parentProcessNames returns nothing where the parent process cannot be read.
// The caller then keeps the environment chain — no host is guessed from
// variables that a grandparent may have left behind.
func parentProcessNames(pid int) []string {
	return nil
}
