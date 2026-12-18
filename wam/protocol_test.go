package wam

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

type goldenStep struct {
	G []any `json:"g"`
	E *struct {
		ID     uint16  `json:"id"`
		Weight int     `json:"weight"`
		Fields [][]any `json:"fields"`
	} `json:"e"`
}

type goldenCase struct {
	Name    string       `json:"name"`
	Channel string       `json:"channel"`
	Seq     uint16       `json:"seq"`
	Steps   []goldenStep `json:"steps"`
	Hex     string       `json:"hex"`
}

// JSON numbers arrive as float64; integral ones are what the web client passes as ints.
func goldenValue(v any) any { return v }

func TestEncoderMatchesWebClient(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Revision string       `json:"revision"`
		Cases    []goldenCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) == 0 {
		t.Fatal("golden.json sem casos")
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			ch := map[string]Channel{"regular": Regular, "realtime": Realtime}[c.Channel]
			enc := NewEncoder(ch, c.Seq)
			for _, s := range c.Steps {
				if s.G != nil {
					enc.Global(uint16(s.G[0].(float64)), goldenValue(s.G[1]))
				}
				if s.E != nil {
					fields := make([]Field, len(s.E.Fields))
					for i, f := range s.E.Fields {
						fields[i] = Field{ID: uint16(f[0].(float64)), Value: goldenValue(f[1])}
					}
					enc.Event(s.E.ID, s.E.Weight, fields)
				}
			}
			if got := hex.EncodeToString(enc.Bytes()); got != c.Hex {
				t.Fatalf("bytes diferentes do cliente web (rev %s)\n got  %s\n want %s", g.Revision, got, c.Hex)
			}
		})
	}
}
