package bench

import (
	"fmt"
	"testing"
)

func load(tb testing.TB, r Row) *Input {
	tb.Helper()
	in, err := Load(r)
	if err != nil {
		tb.Fatalf("%s: %v (run gen.sh first)", r.Name, err)
	}
	return in
}

// ops lists what a decoder can be checked and timed at.
func ops(d Decoder) (list []string) {
	if d.Open != nil {
		list = append(list, "decode")
	}
	if d.Packets != nil {
		list = append(list, "packets")
	}
	if d.Seek != nil {
		list = append(list, "seek")
	}
	return list
}

// TestCorrect fails where this library decodes wrongly. A competitor that does
// is reported, in a CHECK line, and left out of the comparison.
func TestCorrect(t *testing.T) {
	for _, r := range Rows {
		t.Run(r.Name, func(t *testing.T) {
			in := load(t, r)
			for _, d := range Decoders[r.Codec] {
				if asmOnly && d.Asm == "" {
					continue
				}
				if d.Asm != "" {
					fmt.Printf("ASM\t%s\t%s\n", d.Name, d.Asm)
				}
				for _, op := range ops(d) {
					v := Check(in, d, op)
					status, detail := "ok", v.Detail
					if v.Err != nil {
						status, detail = "FAIL", v.Err.Error()
						if d.Name == Ours {
							t.Errorf("%s %s: %v", d.Name, op, v.Err)
						}
					}
					fmt.Printf("CHECK\t%s\t%s\t%s\t%s\t%s\n", r.Name, op, d.Name, status, detail)
				}
			}
		})
	}
}
