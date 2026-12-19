package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrAPIUnavailable reports that an agent CLI was killed at its deadline while
// it was still retrying its vendor's API, so the turn says nothing about the
// writer or the code.
var ErrAPIUnavailable = errors.New("vendor API unavailable")

// claudeStream is what sluice reads from the "stream-json" output of claude.
type claudeStream struct {
	// answer is the final answer; nil when claude printed no result, for
	// example because it was killed.
	answer *string
	// refused lists the file edits claude denied, as tool and path.
	refused []string
	// retrying describes the API retry claude was waiting on when its output
	// ended; empty when it had moved on.
	retrying string
}

// readClaudeStream reads output line by line, skipping lines that are not
// events.
func readClaudeStream(output string) claudeStream {
	var s claudeStream
	for line := range strings.SplitSeq(output, "\n") {
		var event struct {
			Type        string  `json:"type"`
			Subtype     string  `json:"subtype"`
			Result      *string `json:"result"`
			Attempt     int     `json:"attempt"`
			MaxRetries  int     `json:"max_retries"`
			ErrorStatus int     `json:"error_status"`
			Denials     []struct {
				Tool  string `json:"tool_name"`
				Input struct {
					File     string `json:"file_path"`
					Notebook string `json:"notebook_path"`
				} `json:"tool_input"`
			} `json:"permission_denials"`
		}
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		switch {
		case event.Type == "system" && event.Subtype == "api_retry":
			s.retrying = fmt.Sprintf("HTTP %d, retry %d of %d", event.ErrorStatus, event.Attempt, event.MaxRetries)
		case event.Type == "assistant" || event.Type == "user":
			s.retrying = ""
		case event.Type == "result":
			s.answer, s.retrying = event.Result, ""
			for _, d := range event.Denials {
				// A denied shell command is routine; only a denied edit can
				// explain a writer that changed nothing.
				if slices.Contains([]string{"Edit", "Write", "MultiEdit", "NotebookEdit"}, d.Tool) {
					s.refused = append(s.refused, strings.TrimSpace(d.Tool+" "+d.Input.File+d.Input.Notebook))
				}
			}
		}
	}
	return s
}
