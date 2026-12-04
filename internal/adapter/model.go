package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func transcriptFallback(model, path string, env ...string) string {
	if first(model) != "" {
		return model
	}
	file, err := os.Open(path)
	if err != nil {
		return first(env...)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.UseNumber()
	var last string
	for {
		if err := scanValue(decoder, "", &last); err != nil {
			break
		}
	}
	return first(append([]string{last}, env...)...)
}

func scanValue(d *json.Decoder, key string, last *string) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'), json.Delim('['):
		for d.More() {
			childKey := ""
			if token == json.Delim('{') {
				field, err := d.Token()
				if err != nil {
					return err
				}
				childKey, _ = field.(string)
			}
			if err := scanValue(d, childKey, last); err != nil {
				return err
			}
		}
		_, err = d.Token()
	default:
		if value, ok := token.(string); ok && key == "model" && first(value) != "" {
			*last = value
		}
	}
	return err
}

var modelSetting = regexp.MustCompile(`^model\s*=\s*('([^']*)'|"(?:\\.|[^"\\])*")\s*(?:#.*)?$`)

func codexConfigModel(home string) string {
	if home == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		return ""
	}
	var state tomlValue
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		topLevel := state.quotes == "" && state.depth == 0
		state.consume(line)
		if !topLevel {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break
		}
		match := modelSetting.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		if match[1][0] == '\'' {
			return match[2]
		}
		value, _ := strconv.Unquote(match[1])
		return value
	}
	return ""
}

type tomlValue struct {
	quotes string
	depth  int
}

func (v *tomlValue) consume(line string) {
	for i := 0; i < len(line); i++ {
		if v.quotes != "" {
			if v.quotes[0] == '"' && line[i] == '\\' {
				i++
			} else if strings.HasPrefix(line[i:], v.quotes) {
				i += len(v.quotes) - 1
				v.quotes = ""
			}
			continue
		}
		switch line[i] {
		case '#':
			return
		case '[', '{':
			v.depth++
		case ']', '}':
			v.depth--
		case '\'', '"':
			v.quotes = line[i : i+1]
			triple := strings.Repeat(v.quotes, 3)
			if strings.HasPrefix(line[i:], triple) {
				v.quotes = triple
				i += 2
			}
		}
	}
}
