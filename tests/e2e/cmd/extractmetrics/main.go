/*
Copyright 2026 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Command extractmetrics parses a kOps e2e ${ARTIFACTS} directory and prints
// per-node instance-start-to-node-ready timelines and summary metrics.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"k8s.io/kops/tests/e2e/pkg/extractmetrics"
)

func main() {
	format := flag.String("format", "table", "Output format: table, events, or json")
	write := flag.Bool("write", false, "Write metrics.json and metrics.txt into the artifacts directory")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s [flags] <artifacts-dir>\n\nFlags:\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	artifactsDir := flag.Arg(0)

	report, err := extractmetrics.Analyze(artifactsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error analyzing %s: %v\n", artifactsDir, err)
		os.Exit(1)
	}

	if *write {
		if err := extractmetrics.WriteReport(artifactsDir, report); err != nil {
			fmt.Fprintf(os.Stderr, "error writing metrics: %v\n", err)
			os.Exit(1)
		}
	}

	switch *format {
	case "table":
		fmt.Print(extractmetrics.FormatTable(report))
	case "events":
		fmt.Print(extractmetrics.FormatEvents(report))
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "error encoding json: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown format %q (expected table, events, or json)\n", *format)
		os.Exit(2)
	}
}
