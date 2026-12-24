// Package cli implements the pacer command line.
package cli

import "io"

// Main runs one command and returns its exit code. args excludes the program name.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer, version string) int {
	return 1
}
