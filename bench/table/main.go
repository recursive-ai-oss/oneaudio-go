// Command table reads the logs of the correctness test and the benchmarks and
// prints one line per row and operation.
package main

import (
	"bufio"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
)

const ours = "oneaudio"

type key struct{ row, op string }

type result struct{ ns, realtime []float64 }

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	slices.Sort(v)
	return (v[(len(v)-1)/2] + v[len(v)/2]) / 2
}

func main() {
	var order []key
	// The default builds, and those without assembly.
	results := map[key]map[string]*result{}
	plain := map[key]map[string]*result{}
	// The libraries that have assembly, and how it is turned off.
	asm := map[string]string{}
	var failed []string
	seen := map[string]bool{}
	for _, name := range os.Args[1:] {
		f, err := os.Open(name)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		noasm := strings.HasSuffix(name, ".noasm.log")
		s := bufio.NewScanner(f)
		s.Buffer(nil, 1<<20)
		for s.Scan() {
			line := s.Text()
			if c := strings.Split(line, "\t"); len(c) == 3 && c[0] == "ASM" {
				asm[c[1]] = c[2]
				continue
			} else if len(c) >= 6 && c[0] == "CHECK" {
				text := fmt.Sprintf("%s %s %s: %s", c[1], c[2], c[3], c[5])
				// The default build's log is read first: a failure is named
				// again only where the build without assembly differs.
				if noasm && !seen[text] {
					text = fmt.Sprintf("%s %s %s without assembly: %s", c[1], c[2], c[3], c[5])
				}
				if c[4] != "ok" && !seen[text] {
					failed = append(failed, text)
					seen[text] = true
				}
				continue
			}
			w := strings.Fields(line)
			if len(w) < 4 || !strings.HasPrefix(w[0], "Benchmark") {
				continue
			}
			part := strings.SplitN(w[0], "/", 4)
			if len(part) != 4 {
				continue
			}
			k, lib := key{part[1], part[2]}, part[3]
			if results[k] == nil {
				results[k], plain[k] = map[string]*result{}, map[string]*result{}
				order = append(order, k)
			}
			build := results[k]
			if noasm {
				build = plain[k]
			}
			r := build[lib]
			if r == nil {
				r = &result{}
				build[lib] = r
			}
			for i := 2; i+1 < len(w); i += 2 {
				v, err := strconv.ParseFloat(w[i], 64)
				if err != nil {
					continue
				}
				switch w[i+1] {
				case "ns/op":
					r.ns = append(r.ns, v)
				case "x-realtime":
					r.realtime = append(r.realtime, v)
				}
			}
		}
		f.Close()
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "row\toperation\tours\tbest without assembly\tratio\tbar\tbest default build\tratio")
	for _, k := range order {
		value := func(r *result) string {
			t := fmt.Sprintf("%.3g ms", median(r.ns)/1e6)
			if len(r.realtime) > 0 {
				t += fmt.Sprintf(" (%.0fx)", median(r.realtime))
			}
			return t
		}
		// The builds without assembly: a library with none has only the one.
		without := map[string]*result{}
		for lib, r := range results[k] {
			if lib != ours && asm[lib] == "" {
				without[lib] = r
			}
		}
		maps.Copy(without, plain[k])
		defaults := maps.Clone(results[k])
		delete(defaults, ours)

		mine, bar := "-", "-"
		r := results[k][ours]
		if r != nil {
			mine = value(r)
		}
		// compare names the fastest of a set of builds and how ours stands
		// against it.
		compare := func(set map[string]*result) (best, ratio string, x float64) {
			name := ""
			for _, lib := range slices.Sorted(maps.Keys(set)) {
				if name == "" || median(set[lib].ns) < median(set[name].ns) {
					name = lib
				}
			}
			if name == "" {
				return "none", "-", 0
			}
			best, ratio = name+" "+value(set[name]), "-"
			if r != nil {
				x = median(set[name].ns) / median(r.ns)
				ratio = fmt.Sprintf("%.2f", x)
			}
			return best, ratio, x
		}
		best, ratio, x := compare(without)
		dbest, dratio, _ := compare(defaults)
		// The bar is on decoding; opening and seeking are shown for information.
		judged := k.op == "decode" || k.op == "packets"
		switch {
		case !judged:
		case r == nil:
			bar = "NOT MET (no result)"
		case len(without) > 0:
			bar = verdict(x >= 1)
		default:
			bar = verdict(median(r.realtime) >= 100) + " (floor 100x)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", k.row, k.op, mine, best, ratio, bar, dbest, dratio)
	}
	w.Flush()
	fmt.Println("\nratio is the competitor's time over ours: 1 or more means ours is as fast or faster.\nThe bar is against the builds without assembly; oneaudio has none.")
	for _, lib := range slices.Sorted(maps.Keys(asm)) {
		fmt.Printf("  %s has assembly, turned off by %s\n", lib, asm[lib])
	}
	if len(failed) > 0 {
		fmt.Println("\nLeft out, having failed the correctness check:")
		for _, f := range failed {
			fmt.Println("  " + f)
		}
	}
}

func verdict(met bool) string {
	if met {
		return "met"
	}
	return "NOT MET"
}
