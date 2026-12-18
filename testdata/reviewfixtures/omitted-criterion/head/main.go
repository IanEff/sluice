// Package main lists words from stdin.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

func main() { os.Exit(run(os.Stdin, os.Stdout, len(os.Args) > 1 && os.Args[1] == "-upper")) }

func run(in *os.File, out *os.File, upper bool) int {
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		line := sc.Text()
		if upper {
			line = strings.ToUpper(line)
		}
		fmt.Fprintln(out, line)
	}
	return 0
}
