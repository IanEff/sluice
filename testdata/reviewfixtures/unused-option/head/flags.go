package fixture

import (
	"flag"
	"time"
)

// ParseFlags builds Options from command-line arguments.
func ParseFlags(args []string) (Options, error) {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	var o Options
	fs.StringVar(&o.BaseURL, "base", "http://localhost", "base URL")
	fs.DurationVar(&o.Timeout, "timeout", 5*time.Second, "request timeout")
	err := fs.Parse(args)
	return o, err
}
