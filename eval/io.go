package eval

import (
	"bufio"
	"encoding/json"
	"os"
)

// Splits: prompts are tuned on dev only; test is held out for the reported numbers.
var Splits = map[string]struct {
	Seed uint64
	Per  map[string]int
}{
	"dev":  {1, map[string]int{"standard": 4, "tip": 2, "currency": 2, "split": 2, "no_date": 2, "injection": 2, "merchant": 2}},
	"test": {2, map[string]int{"standard": 14, "tip": 6, "currency": 6, "split": 5, "no_date": 5, "injection": 6, "merchant": 6}},
}

func Write(path string, cases []Case) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	for _, c := range cases {
		if err := enc.Encode(c); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}

func Load(path string) ([]Case, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var cases []Case
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var c Case
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			return nil, err
		}
		cases = append(cases, c)
	}
	return cases, sc.Err()
}
