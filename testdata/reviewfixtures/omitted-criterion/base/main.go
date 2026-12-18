// Package main lists words from stdin.
package main

import (
	"bufio"
	"fmt"
	"os"
)

func main() { os.Exit(run(os.Stdin, os.Stdout)) }

func run(in *os.File, out *os.File) int {
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		fmt.Fprintln(out, sc.Text())
	}
	return 0
}
