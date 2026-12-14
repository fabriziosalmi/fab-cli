package cli

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/datapack"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

// tryRouteDatapackL3 resolves Level-3 Airlock structured data packs
// (`fab <namespace> [tokens...]`, for example a synced `price` pack).
// Strictly offline (0 bytes network).
func tryRouteDatapackL3(streams IO, opts Options, mode posture.Mode, cfgDir, target string, targetArgs []string) (int, bool) {
	store, err := datapack.Load(cfgDir, datapack.DefaultAirlockDir())
	if err != nil {
		return 0, false
	}
	pack, ok := store.Lookup(target)
	if !ok {
		return 0, false
	}

	args, trailingJSON := stripTrailingJSON(targetArgs)
	if trailingJSON {
		opts.JSON = true
	}

	qOpts := datapack.QueryOptions{
		Where: make(map[string]string),
		Min:   make(map[string]float64),
		Max:   make(map[string]float64),
	}

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-h", "--help":
			fmt.Fprintf(streams.Stdout, "Usage: fab %s [tokens...] [--where col=val] [--min col=num] [--max col=num] [--sort col] [--desc] [--limit N] [--json]\n%s\n", pack.Namespace, pack.Title)
			return 0, true
		case "--desc":
			qOpts.Desc = true
		case "--sort":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, "--sort requires a column name"), true
			}
			i++
			qOpts.SortBy = args[i]
		case "--limit", "-n":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, "--limit requires a positive integer"), true
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n <= 0 {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, fmt.Sprintf("invalid --limit %q", args[i])), true
			}
			qOpts.Limit = n
		case "--where", "-w":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, "--where requires col=val"), true
			}
			i++
			k, v, ok := strings.Cut(args[i], "=")
			if !ok || strings.TrimSpace(k) == "" {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, fmt.Sprintf("invalid --where %q (expected col=val)", args[i])), true
			}
			qOpts.Where[strings.TrimSpace(k)] = strings.TrimSpace(v)
		case "--min":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, "--min requires col=num"), true
			}
			i++
			k, v, ok := strings.Cut(args[i], "=")
			num, numErr := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if !ok || strings.TrimSpace(k) == "" || numErr != nil {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, fmt.Sprintf("invalid --min %q (expected col=num)", args[i])), true
			}
			qOpts.Min[strings.TrimSpace(k)] = num
		case "--max":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, "--max requires col=num"), true
			}
			i++
			k, v, ok := strings.Cut(args[i], "=")
			num, numErr := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if !ok || strings.TrimSpace(k) == "" || numErr != nil {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, fmt.Sprintf("invalid --max %q (expected col=num)", args[i])), true
			}
			qOpts.Max[strings.TrimSpace(k)] = num
		default:
			if strings.HasPrefix(a, "-") {
				return emitError(streams, opts.JSON, pack.Namespace, mode, output.ErrUsage, unknownArg(a, pack.Namespace)), true
			}
			qOpts.Tokens = append(qOpts.Tokens, a)
		}
	}

	res := pack.Query(qOpts, time.Now().UTC())
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: pack.Namespace,
			OK:      res.Total > 0,
			Posture: mode,
			Data: map[string]any{
				"routed_via": "L3:datapack",
				"result":     res,
			},
		})
		if res.Total == 0 {
			return 1, true
		}
		return 0, true
	}

	if res.Total == 0 {
		fmt.Fprintf(streams.Stderr, "fab %s: no matching rows in offline datapack (origin=%s, updated=%s)\n", pack.Namespace, res.Origin, res.UpdatedAt)
		return 1, true
	}

	renderDatapackTable(streams, res)
	return 0, true
}

func renderDatapackTable(streams IO, res *datapack.QueryResult) {
	st := ui.NewStyle(streams.Stdout, false)

	// Show active filter summary line when narrowed.
	if len(res.Filters) > 0 {
		keys := make([]string, 0, len(res.Filters))
		for k := range res.Filters {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+res.Filters[k])
		}
		fmt.Fprintf(streams.Stdout, "%s %s\n", st.Bold(st.Cyan(res.Namespace)), st.Dim("· "+strings.Join(parts, ", ")))
	}

	// Hide all-zero columns (e.g. vram_gb when querying VPS plans) for clean terminal density.
	cols := make([]string, 0, len(res.Columns))
	for _, c := range res.Columns {
		if c == "vram_gb" && allZeroCol(res.Rows, c) {
			continue
		}
		cols = append(cols, c)
	}

	headers := make([]string, len(cols))
	widths := make([]int, len(cols))
	isNum := make([]bool, len(cols))
	for i, c := range cols {
		headers[i] = datapackHeader(c)
		widths[i] = len(headers[i])
		isNum[i] = isNumericDatapackCol(c)
	}

	formatted := make([][]string, len(res.Rows))
	for rIdx, row := range res.Rows {
		formatted[rIdx] = make([]string, len(cols))
		for cIdx, c := range cols {
			val := formatDatapackCell(c, row[c])
			formatted[rIdx][cIdx] = val
			if len(val) > widths[cIdx] {
				widths[cIdx] = len(val)
			}
		}
	}

	// Header (zero trailing spaces on last column)
	var hdr strings.Builder
	for i, h := range headers {
		if i > 0 {
			hdr.WriteString("  ")
		}
		switch {
		case isNum[i]:
			hdr.WriteString(fmt.Sprintf("%*s", widths[i], h))
		case i == len(headers)-1:
			hdr.WriteString(h)
		default:
			hdr.WriteString(fmt.Sprintf("%-*s", widths[i], h))
		}
	}
	fmt.Fprintln(streams.Stdout, st.Bold(hdr.String()))

	// Rows
	for _, row := range formatted {
		var line strings.Builder
		for i, cell := range row {
			if i > 0 {
				line.WriteString("  ")
			}
			var padded string
			switch {
			case isNum[i]:
				padded = fmt.Sprintf("%*s", widths[i], cell)
			case i == len(row)-1:
				padded = cell
			default:
				padded = fmt.Sprintf("%-*s", widths[i], cell)
			}
			if i == 0 {
				line.WriteString(st.Cyan(padded))
			} else if strings.Contains(cols[i], "price") {
				line.WriteString(st.Green(padded))
			} else {
				line.WriteString(padded)
			}
		}
		fmt.Fprintln(streams.Stdout, line.String())
	}

	source := res.Source
	if source == "" {
		source = "NOT DECLARED by the pack"
	}
	footer := fmt.Sprintf("\n%d rows · origin=%s · updated=%s · source: %s", res.Total, res.Origin, res.UpdatedAt, source)
	if res.Stale {
		footer += fmt.Sprintf(" · STALE (%dd old — refresh via 'fab airlock --datapacks <dir>')", res.AgeDays)
		fmt.Fprintln(streams.Stdout, st.Yellow(footer))
	} else {
		fmt.Fprintln(streams.Stdout, st.Dim(footer))
	}
}

func datapackHeader(col string) string {
	switch strings.ToLower(col) {
	case "price_eur_month":
		return "EUR/MO"
	case "ram_gb":
		return "RAM"
	case "vram_gb":
		return "VRAM"
	case "disk_gb":
		return "DISK"
	default:
		return strings.ToUpper(col)
	}
}

func isNumericDatapackCol(col string) bool {
	c := strings.ToLower(col)
	return c == "vcpu" || strings.HasSuffix(c, "_gb") || strings.Contains(c, "price")
}

func allZeroCol(rows []map[string]any, col string) bool {
	for _, r := range rows {
		v, ok := r[col]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			if x != 0 {
				return false
			}
		case int:
			if x != 0 {
				return false
			}
		default:
			if strings.TrimSpace(fmt.Sprint(x)) != "" && strings.TrimSpace(fmt.Sprint(x)) != "0" {
				return false
			}
		}
	}
	return true
}

func formatDatapackCell(col string, v any) string {
	if v == nil {
		return "-"
	}
	if f, ok := v.(float64); ok {
		if strings.Contains(col, "price") {
			return fmt.Sprintf("€%.2f", f)
		}
		if strings.HasSuffix(col, "_gb") {
			if f == float64(int64(f)) {
				return fmt.Sprintf("%dG", int64(f))
			}
			return fmt.Sprintf("%.1fG", f)
		}
		if f == float64(int64(f)) {
			return strconv.FormatInt(int64(f), 10)
		}
		return strconv.FormatFloat(f, 'f', 2, 64)
	}
	return fmt.Sprint(v)
}
