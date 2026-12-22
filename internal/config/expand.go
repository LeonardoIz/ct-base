package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/LeonardoIz/ct-base/internal/tmpl"
)

// decodeFile reads the YAML file at path into v, expanding ${VAR}.
func decodeFile(path string, v any) error {
	n, err := parseFile(path, v)
	if err == nil && n != nil {
		if err = expandNode(n, ""); err == nil {
			err = n.Decode(v)
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// yamlFiles lists dir/*.yaml and dir/*.yml in lexical order.
func yamlFiles(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
	more, _ := filepath.Glob(filepath.Join(dir, "*.yml"))
	files = append(files, more...)
	slices.Sort(files)
	return files
}

// merge returns the mapping base with the keys of over replaced, or removed where over has
// null. With deep, env and rlimits are merged key by key instead of replaced.
func merge(base, over *yaml.Node, deep bool) *yaml.Node {
	if over == nil {
		return base
	}
	for base != nil && base.Kind == yaml.AliasNode {
		base = base.Alias
	}
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Line: over.Line}
	if base != nil && base.Kind == yaml.MappingNode {
		out.Line, out.Content = base.Line, slices.Clone(base.Content)
	}
	for i := 0; i+1 < len(over.Content); i += 2 {
		k, v := over.Content[i], over.Content[i+1]
		at := -1
		for j := 0; j+1 < len(out.Content); j += 2 {
			if out.Content[j].Value == k.Value {
				at = j
			}
		}
		switch {
		case at < 0:
			out.Content = append(out.Content, k, v) // null too: it may hide a key merged with <<
		case v.ShortTag() == "!!null":
			out.Content = slices.Delete(out.Content, at, at+2)
		case deep && (k.Value == "env" || k.Value == "rlimits") && v.Kind == yaml.MappingNode:
			out.Content[at+1] = merge(out.Content[at+1], v, false)
		default:
			out.Content[at+1] = v
		}
	}
	return out
}

// loadService reads a service file and its overrides (<file>.d/*.yaml). It returns nil, and
// adds the name to off, if the service is disabled; the variables of a disabled service need
// not be set. The names in secrets are added to claimed.
func loadService(path string, off, claimed map[string]bool, check bool) (*Service, error) {
	s := &Service{}
	n, err := parseFile(path, s)
	if err != nil {
		return nil, err
	}
	stem := strings.TrimSuffix(strings.TrimSuffix(path, ".yaml"), ".yml")
	for _, o := range yamlFiles(stem + ".d") {
		over, err := parseFile(o, s)
		if err == nil && over != nil && over.Kind != yaml.MappingNode {
			err = errors.New("must be a mapping")
		}
		if err != nil {
			return nil, fmt.Errorf("override %s: %w", o, err)
		}
		n = merge(n, over, true)
	}
	name := filepath.Base(stem)
	if err := decodeKey(n, "name", &name); err != nil {
		return nil, err
	}
	// Even a disabled service keeps its secrets from the others.
	var secrets []string
	if err := decodeKey(n, "secrets", &secrets); err == nil {
		for _, k := range secrets {
			claimed[strings.TrimSuffix(k, "?")] = true
		}
	}
	if off[name] {
		return nil, nil
	}
	enabled := ""
	err = decodeKey(n, "enabled", &enabled)
	if err == nil && enabled != "" {
		on, perr := strconv.ParseBool(strings.TrimSpace(enabled))
		if perr != nil {
			return nil, fmt.Errorf("enabled: %q is not a boolean", enabled)
		}
		if !on {
			off[name] = true
			return nil, nil
		}
	}
	if err == nil && n != nil {
		if err = expandNode(n, ""); err == nil {
			err = n.Decode(s)
		}
	}
	s.Name = name
	for i, k := range s.Secrets {
		if k, ok := strings.CutSuffix(k, "?"); ok {
			s.Secrets[i] = k
			s.Optional = append(s.Optional, k)
		}
	}
	var missing *tmpl.MissingError
	if check && errors.As(err, &missing) {
		s = &Service{Name: name, Exec: []string{"-"}, Unresolved: err}
		if err := decodeKey(n, "depends", &s.Depends); err != nil && !errors.As(err, &missing) {
			return nil, err
		}
		return s, nil
	}
	return s, err
}

// parseFile parses the YAML file at path and rejects keys that v's type does not have.
// It returns nil for an empty file.
func parseFile(path string, v any) (*yaml.Node, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Node.Decode has no KnownFields, so look for unknown keys in a first pass, ignoring
	// its other errors: a ${VAR} is not a number or a duration yet.
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	err = d.Decode(reflect.New(reflect.TypeOf(v).Elem()).Interface())
	var te *yaml.TypeError
	switch {
	case err == io.EOF:
		return nil, nil
	case errors.As(err, &te):
		te.Errors = slices.DeleteFunc(te.Errors, func(e string) bool { return !strings.Contains(e, "not found in type") })
		if len(te.Errors) > 0 {
			return nil, te
		}
	case err != nil:
		return nil, err
	}
	var n yaml.Node
	if err := yaml.Unmarshal(b, &n); err != nil {
		return nil, err
	}
	if len(n.Content) == 0 {
		return nil, nil
	}
	return n.Content[0], nil
}

// expandNode replaces ${VAR} in every value (not key) under n. Values are expanded after
// parsing, so a variable can never add keys or list items.
func expandNode(n *yaml.Node, key string) error {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			if key != "" {
				k = key + "." + k
			}
			if err := expandNode(n.Content[i+1], k); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			if err := expandNode(c, key+"["+strconv.Itoa(i)+"]"); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if !strings.Contains(n.Value, "${") {
			return nil
		}
		v, err := tmpl.Expand(n.Value, os.LookupEnv)
		if err != nil {
			return fmt.Errorf("line %d: %s: %w", n.Line, key, err)
		}
		n.Value = v
		if n.Style&yaml.TaggedStyle != 0 {
			return nil
		}
		// "${N}" may stand for a number or a boolean, even quoted (flow lists need the
		// quotes); string fields still get the text as is. Anything else is a string:
		// null or a date must not change meaning.
		n.Style, n.Tag = 0, ""
		if t := n.ShortTag(); t != "!!int" && t != "!!float" && t != "!!bool" {
			n.Tag = "!!str"
		}
	}
	return nil // aliases: their anchor is in the same file and is expanded there
}

// decodeKey expands and decodes one key of the mapping n into v, leaving n as it is.
func decodeKey(n *yaml.Node, key string, v any) error {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			c := cloneNode(n.Content[i+1])
			if err := expandNode(c, key); err != nil {
				return err
			}
			return c.Decode(v)
		}
	}
	return nil
}

func cloneNode(n *yaml.Node) *yaml.Node {
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, x := range n.Content {
		c.Content[i] = cloneNode(x)
	}
	return &c
}
