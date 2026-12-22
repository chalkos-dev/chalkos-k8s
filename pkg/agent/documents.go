package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/chalkos-dev/chalkos/pkg/config"
)

// GrantedDocuments reads the documents of kind from the credentials directory dir, in the order of
// their names. chalkd grants a unit the documents of a withheld kind there, each as
// document_<Kind>.<name>.json. It returns none when dir is empty, as outside a unit.
func GrantedDocuments(dir, kind string) ([]config.Document, error) {
	if dir == "" {
		return nil, nil
	}
	files, err := filepath.Glob(filepath.Join(dir, "document_"+kind+".*.json"))
	if err != nil {
		return nil, err
	}
	var docs []config.Document
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		docs = append(docs, config.FromObject(obj))
	}
	return docs, nil
}
