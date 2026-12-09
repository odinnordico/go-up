// Package main is the executable entrypoint for go-up.
package main

import (
	"os"

	"github.com/odinnordico/go-up/internal/cli"
)

func run() int {
	return cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
}

func main() {
	os.Exit(run())
}
