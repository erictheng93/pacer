package cli

import "os"

// needsForward is false: the console sends Ctrl+C to the command as well.
func needsForward(os.Signal) bool { return false }
