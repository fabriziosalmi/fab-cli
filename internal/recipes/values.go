package recipes

import (
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// domainRe is stricter than hostRe: in a sentence only a name with a dot and an
// alphabetic last label can be taken for a host.
var domainRe = regexp.MustCompile(`^(?i:[a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+(?i:[a-z]{2,24})$`)

// hostIn returns the host a word names: a domain, an address or a URL.
func hostIn(word string) string {
	if strings.Contains(word, "://") {
		if u, err := url.Parse(word); err == nil {
			word = u.Hostname()
		}
	}
	if _, err := netip.ParseAddr(word); err == nil || domainRe.MatchString(word) {
		return word
	}
	return ""
}

// pathIn does not take "~/x": recipes run without a shell, nobody would expand it.
func pathIn(word string) string {
	if word == "." || word == ".." || strings.HasPrefix(word, "/") || strings.HasPrefix(word, "./") ||
		strings.HasPrefix(word, "../") {
		return word
	}
	return ""
}

// fileRe is a file name with a type: "ferie.mp4", "docs/nota.md". A leading dash
// would be an option of the tool.
var fileRe = regexp.MustCompile(`^[^-\s:@?*<>|][^\s:@?*<>|]*\.([A-Za-z][A-Za-z0-9]{1,5})$`)

// fileType returns the type of the file a word names, in lower case.
func fileType(word string) string {
	if m := fileRe.FindStringSubmatch(word); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

// notDomains are file types that are not top level domains: "cert.pem" looks
// like a host and cannot be one.
var notDomains = map[string]bool{"pem": true, "crt": true, "cer": true, "key": true, "pdf": true, "docx": true, "xlsx": true,
	"png": true, "jpg": true, "jpeg": true, "webp": true, "gif": true, "heic": true, "mkv": true, "avi": true, "wav": true,
	"json": true, "yaml": true, "yml": true, "toml": true, "xml": true, "html": true, "csv": true, "txt": true, "log": true,
	"svg": true, "bmp": true, "tif": true, "tiff": true, "avif": true, "mp4": true, "mp3": true, "m4a": true, "m4v": true,
	"db": true, "sqlite": true, "lock": true, "bash": true, "tar": true, "gz": true, "iso": true, "dmg": true,
	"pfx": true, "p12": true, "p7b": true, "der": true, "csr": true, "pptx": true, "odt": true, "rtf": true, "epub": true, "flac": true, "ogg": true, "webm": true}

func valueWords(query string) []string {
	words := strings.Fields(query)
	for i, w := range words {
		w = strings.TrimLeft(w, `"'(`)
		if len(w) > 1 && w != ".." {
			w = strings.TrimRight(w, `"'),;:?!.`)
		}
		words[i] = w
	}
	return words
}

// here are the names of the machine that every recipe is about.
var here = map[string]bool{"machine": true, "computer": true, "laptop": true, "pc": true, "mac": true, "macos": true, "linux": true, "server": true, "macchina": true}

// withoutValues drops hosts, addresses, numbers and paths from a query, and the
// names of this machine: they do not say which recipe is wanted.
func withoutValues(query string) string {
	var out []string
	for _, w := range valueWords(query) {
		if _, err := strconv.Atoi(w); err == nil || measureRe.MatchString(w) || hostIn(w) != "" || pathIn(w) != "" || here[strings.ToLower(w)] {
			continue
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// measureRe is a size of a picture: no subject either. "16GB" can be one, in
// "best local model for 16GB of RAM".
var measureRe = regexp.MustCompile(`^(?i:[0-9]+(px|dpi))$`)

// numberRe is a number, alone or glued to a unit.
var numberRe = regexp.MustCompile(`^([0-9]+)(\pL*|%)$`)

var upTo = setOf(`to at a ad max massimo`)

// numberAt returns the number that words[i] is when its unit says that it is for
// spec. "25 MB" is not a quality and "50%" is not a size in pixels.
func numberAt(words []string, i int, spec ParamSpec) string {
	m := numberRe.FindStringSubmatch(words[i])
	if m == nil {
		return ""
	}
	is := func(j int) bool {
		return j >= 0 && j < len(words) && words[j] != "" && slices.Contains(spec.Units, strings.ToLower(words[j]))
	}
	switch {
	case m[2] != "":
		if slices.Contains(spec.Units, strings.ToLower(m[2])) {
			return m[1]
		}
	case is(i-1) || is(i+1):
		return m[1]
	case slices.Contains(spec.Units, "") && i > 0 && upTo[strings.ToLower(words[i-1])] &&
		(i == len(words)-1 || fileType(words[i+1]) != ""):
		return m[1]
	}
	return ""
}

var between = setOf(`e ed and with con then poi + &`)

// pairIn finds the two files of a recipe that needs two: "unisci a.pdf e b.pdf".
// They are in the order of the sentence when nothing but "and" is between them,
// or their types say which is which.
func (r Recipe) pairIn(query string) map[string]string {
	var names []string // in the order of the command line
	for _, v := range r.Variants {
		for _, stage := range v.Stages {
			for _, arg := range stage {
				for _, name := range extractPlaceholders(arg) {
					if spec := r.Params[name]; spec.Type == "path" && spec.Required && !slices.Contains(names, name) {
						names = append(names, name)
					}
				}
			}
		}
	}
	if len(names) != 2 {
		return nil
	}
	fits := func(file, name string) bool { return slices.Contains(r.Params[name].Ext, fileType(file)) }
	var files []string
	joined := true
	for _, w := range valueWords(query) {
		switch {
		case fits(w, names[0]) || fits(w, names[1]):
			files = append(files, w)
		case len(files) == 1 && !between[strings.ToLower(w)]:
			joined = false
		}
	}
	if len(files) != 2 || files[0] == files[1] {
		return nil
	}
	as := func(a, b string) map[string]string { return map[string]string{names[0]: a, names[1]: b} }
	inOrder := fits(files[0], names[0]) && fits(files[1], names[1])
	swapped := fits(files[1], names[0]) && fits(files[0], names[1])
	switch {
	case inOrder && !swapped:
		return as(files[0], files[1])
	case swapped && !inOrder:
		return as(files[1], files[0])
	case inOrder && joined && slices.Equal(r.Params[names[0]].Ext, r.Params[names[1]].Ext):
		return as(files[0], files[1])
	}
	return nil
}

// ParamsIn finds in a query the values of the parameters of r. It only takes
// what cannot be anything else: a host, an address, a path, a record type, a
// number with its unit. Names of services and containers are never guessed.
func ParamsIn(r Recipe, query string) map[string]string {
	out := make(map[string]string)
	paths := 0
	for _, spec := range r.Params {
		if spec.Type == "path" && spec.Required {
			paths++
		}
	}
	if paths == 2 {
		maps.Copy(out, r.pairIn(query))
	}
	words := valueWords(query)
	for name, spec := range r.Params {
		// pairIn looked at the two files; where to write is for the person to say.
		if spec.Type == "path" && (spec.Required && paths > 1 || r.creates(name)) {
			continue
		}
		found := ""
		ambiguous := false
		for i, w := range words {
			v := ""
			switch spec.Type {
			case "host":
				if !notDomains[fileType(w)] {
					v = hostIn(w)
				}
			case "path":
				if ext := fileType(w); len(spec.Ext) == 0 {
					v = pathIn(w)
				} else if slices.Contains(spec.Ext, ext) {
					v = w
				}
			case "url":
				if strings.Contains(w, "://") {
					v = w
				}
			case "port", "pid":
				// A value with a default is only taken when the word before says what it is.
				if spec.Required || spec.Type == "port" && i > 0 && portWords[strings.ToLower(words[i-1])] {
					v = w
				}
			case "int":
				v = numberAt(words, i, spec)
			case "enum":
				for _, allowed := range spec.Values {
					if len(w) > 1 && strings.EqualFold(w, allowed) {
						v = allowed
					}
				}
			}
			if v == "" || ValidateParamValue(name, spec, v) != nil || v == found {
				continue
			}
			if found != "" {
				ambiguous = true
			}
			found = v
		}
		if found != "" && !ambiguous {
			out[name] = found
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var portWords = setOf(`port porta ports porte`)

// amountRe is a number that a person writes because it matters: "50%", "1.3", "25MB".
var amountRe = regexp.MustCompile(`^(?i:[0-9]+([.,][0-9]+)?(%|px|dpi|[kmgt]b?)?)$`)

// unusedNumbers lists the numbers of the query that are in none of the values
// taken from it, so that nobody runs the command thinking that they count.
func unusedNumbers(taken map[string]string, query string) []string {
	var out []string
	words := valueWords(query)
	for i, w := range words {
		if !amountRe.MatchString(w) {
			continue
		}
		number := strings.TrimRight(strings.ToLower(w), "%abcdefghijklmnopqrstuvwxyz")
		used := false
		for _, v := range taken {
			used = used || v == w || v == number
		}
		if used {
			continue
		}
		if i+1 < len(words) && unitWords[strings.ToLower(words[i+1])] {
			w += " " + words[i+1]
		}
		out = append(out, w)
	}
	return out
}

var unitWords = setOf(`mb kb gb tb px dpi pixel pixels percent percento secondi seconds minuti minutes ore hours giorni days`)

// refuses reports whether the query names a file and the recipe only reads files
// of other types.
func (r Recipe) refuses(query string) bool {
	var takes []string
	for _, spec := range r.Params {
		takes = append(takes, spec.Ext...)
	}
	if len(takes) == 0 {
		return false
	}
	named := false
	for _, w := range valueWords(query) {
		ext := fileType(w)
		if slices.Contains(takes, ext) {
			return false
		}
		named = named || notDomains[ext] || ext == "md" // also a domain, but no recipe that reads files wants one
	}
	return named
}

// needs reports whether the recipe has a required value of that type, or of any.
func (r Recipe) needs(kind string) bool {
	for _, spec := range r.Params {
		if spec.Required && (kind == "" || spec.Type == kind) {
			return true
		}
	}
	return false
}

// usesTarget reports whether the query has a machine or a file that the recipe
// works on.
func usesTarget(r Recipe, query string) bool {
	for name := range ParamsIn(r, query) {
		if t := r.Params[name].Type; t == "host" || t == "path" || t == "url" {
			return true
		}
	}
	return false
}

// creates reports whether a parameter names a file that the recipe writes. A
// required path is what it reads, even when the new file takes its name from it.
func (r Recipe) creates(name string) bool {
	return !r.Params[name].Required && slices.ContainsFunc(r.Variants, func(v Variant) bool { return strings.Contains(v.Creates, "{"+name+"}") })
}

// ParamNames lists the parameters of r: the required ones first, then by name.
func ParamNames(r Recipe) []string {
	names := slices.Sorted(maps.Keys(r.Params))
	slices.SortStableFunc(names, func(a, b string) int {
		switch ra, rb := r.Params[a].Required, r.Params[b].Required; {
		case ra == rb:
			return 0
		case ra:
			return -1
		default:
			return 1
		}
	})
	return names
}
