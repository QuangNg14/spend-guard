// Command receipts writes the synthetic labeled receipt sets to eval/dev.jsonl and eval/test.jsonl.
package main

import (
	"fmt"
	"log"
	"path/filepath"

	"github.com/QuangNg14/spend-guard/eval"
)

func main() {
	for _, split := range []string{"dev", "test"} {
		s := eval.Splits[split]
		cases := eval.Generate(split, s.Seed, s.Per)
		path := filepath.Join("eval", split+".jsonl")
		if err := eval.Write(path, cases); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s: %d cases\n", path, len(cases))
	}
}
