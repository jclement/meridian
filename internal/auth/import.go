// Key imports validate settings first, then generate new secrets in one SQLite transaction.
package auth

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jclement/meridian/internal/httpx"
)

type importedKey struct {
	Key
	Secret string `json:"secret"`
}

func (a *Admin) importKeys(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Format  string `json:"format"`
		Content string `json:"content"`
		DryRun  bool   `json:"dry_run"`
	}
	if !httpx.Decode(w, r, &input) {
		return
	}
	keys, err := decodeImport(input.Format, input.Content)
	if err != nil {
		adminError(w, err)
		return
	}
	if input.DryRun {
		httpx.JSON(w, 200, keys)
		return
	}
	ctx := r.Context()
	tx, err := a.store.DB.BeginTx(ctx, nil)
	if err != nil {
		adminError(w, err)
		return
	}
	defer tx.Rollback()
	results := make([]importedKey, 0, len(keys))
	for _, item := range keys {
		key, secret, err := createKey(ctx, tx, item)
		if err != nil {
			adminError(w, err)
			return
		}
		results = append(results, importedKey{key, secret})
	}
	if err := tx.Commit(); err != nil {
		adminError(w, err)
		return
	}
	a.invalidateAccess()
	httpx.JSON(w, 201, results)
}

func decodeImport(format, content string) ([]KeyInput, error) {
	var keys []KeyInput
	content = strings.TrimPrefix(content, "\ufeff")
	switch format {
	case "json":
		if err := json.Unmarshal([]byte(content), &keys); err != nil {
			return nil, Invalid("The JSON file must contain an array of key settings. " + err.Error())
		}
	case "csv":
		var err error
		keys, err = decodeCSV(content)
		if err != nil {
			return nil, err
		}
	default:
		return nil, Invalid("Choose a CSV or JSON file.")
	}
	if len(keys) == 0 || len(keys) > 100 {
		return nil, Invalid("Import between 1 and 100 keys at a time.")
	}
	for i := range keys {
		if err := validateKey(&keys[i]); err != nil {
			return nil, Invalid(fmt.Sprintf("Row %d: %s", i+1, err))
		}
	}
	return keys, nil
}

func decodeCSV(content string) ([]KeyInput, error) {
	reader := csv.NewReader(strings.NewReader(content))
	rows, err := reader.ReadAll()
	if err != nil || len(rows) < 2 {
		return nil, Invalid("The CSV file needs a header and at least one data row.")
	}
	columns := map[string]int{}
	for i, name := range rows[0] {
		columns[strings.ToLower(strings.TrimSpace(name))] = i
	}
	keys := make([]KeyInput, 0, len(rows)-1)
	for index, row := range rows[1:] {
		key, err := csvKey(columns, row)
		if err != nil {
			return nil, Invalid(fmt.Sprintf("Row %d: %s", index+2, err))
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func csvKey(columns map[string]int, row []string) (KeyInput, error) {
	field := func(name string) string {
		if index, ok := columns[name]; ok {
			return strings.TrimSpace(row[index])
		}
		return ""
	}
	key := KeyInput{Name: field("name"), Note: field("note"), Groups: strings.Fields(field("groups")), Origins: strings.Fields(field("origins"))}
	if raw := field("requests per minute"); raw != "" {
		rate, err := strconv.Atoi(raw)
		if err != nil {
			return key, fmt.Errorf("requests per minute must be an integer")
		}
		key.RateLimit = rate
	}
	if raw := field("enabled"); raw != "" {
		enabled, err := strconv.ParseBool(raw)
		if err != nil {
			return key, fmt.Errorf("enabled must be true or false")
		}
		key.Enabled = &enabled
	}
	if raw := field("expires"); raw != "" {
		expires, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return key, fmt.Errorf("expires must be a Unix timestamp")
		}
		key.Expires = &expires
	}
	return key, nil
}
