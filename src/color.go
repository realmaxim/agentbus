package main

import (
	"os"
	"strings"
)

// Tags in the help text: {h} heading, {n} step, {c} something to type, {v} a part to fill in, {d} less important, {/} end.
var tags = map[string]string{
	"{h}": "\x1b[1;33m", "{n}": "\x1b[1;32m", "{c}": "\x1b[1;36m", "{v}": "\x1b[35m", "{d}": "\x1b[90m", "{/}": "\x1b[0m",
}

// paint turns the tags into colours, or drops them.
func paint(text string, color bool) string {
	for tag, code := range tags {
		if !color {
			code = ""
		}
		text = strings.ReplaceAll(text, tag, code)
	}
	return text
}

// colorful says whether the output is a terminal that shows colours. NO_COLOR is the common way to refuse them.
func colorful() bool {
	return os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && terminal(os.Stdout)
}
