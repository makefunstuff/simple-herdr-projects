package main

import (
	_ "embed"
	"strings"
)

// The agent guides shp hands out. They are files so a person can read them,
// and embedded so shp needs nothing outside its binary.

//go:embed templates/worker.md
var workerGuide string

//go:embed templates/reviewer.md
var reviewerGuide string

//go:embed templates/coordinator.md
var coordinatorGuide string

// fillGuide replaces a guide's named placeholders with one task's or space's values.
func fillGuide(text string, pairs ...string) string {
	return strings.NewReplacer(pairs...).Replace(text)
}
