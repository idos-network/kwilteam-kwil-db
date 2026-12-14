//go:build linux || darwin

// Command key-permissions checks the Unix modes of explicit, operator-owned
// kwil-cli exports. It never reads their contents or discovers files by name.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"syscall"
)

func main() {
	repair := flag.Bool("repair", false, "remove group and other permissions from the listed files")
	flag.Parse()
	if !check(flag.Args(), *repair, os.Stdout) {
		os.Exit(1)
	}
}

func check(paths []string, repair bool, out io.Writer) bool {
	if len(paths) == 0 {
		fmt.Fprintln(out, "Supply the paths of known key exports. No files checked.")
		return false
	}
	var exposed, repaired, unresolved int
	for i, path := range paths {
		status := inspect(path, repair)
		switch status {
		case "exposed":
			exposed++
		case "repaired":
			repaired++
		case "private":
			continue
		default:
			unresolved++
		}
		// Refer to the operator's list by position, without logging file names.
		fmt.Fprintf(out, "entry %d: %s\n", i+1, status)
	}
	fmt.Fprintf(out, "entries=%d exposed=%d repaired=%d unresolved=%d\n", len(paths), exposed, repaired, unresolved)
	return exposed == 0 && unresolved == 0
}

func ownedFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	mode := info.Mode()
	return ok && mode.IsRegular() && mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0o111) == 0 &&
		stat.Nlink == 1 && int(stat.Uid) == os.Geteuid()
}

func inspect(path string, repair bool) string {
	info, err := os.Lstat(path)
	if err != nil || !ownedFile(info) {
		return "unresolved"
	}
	if info.Mode().Perm()&0o077 == 0 {
		return "private"
	}
	if !repair {
		return "exposed"
	}

	// Never chmod a path after checking it by name. Verify the opened file is
	// still the same single-link regular file, and change only that descriptor.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return "unresolved"
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !ownedFile(current) || !os.SameFile(info, current) {
		return "unresolved"
	}
	// A read-only key stays read-only. Never grant a new permission.
	mode := current.Mode().Perm() & 0o600
	if err := f.Chmod(mode); err != nil {
		return "unresolved"
	}
	after, err := os.Lstat(path)
	if err != nil || !ownedFile(after) || !os.SameFile(current, after) || after.Mode().Perm() != mode {
		return "unresolved"
	}
	return "repaired"
}
