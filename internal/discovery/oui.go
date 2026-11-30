package discovery

import (
	"encoding/csv"
	"errors"
	"io"
	"os"
	"strings"
)

// OUI maps the first three bytes of a MAC address (the "organizationally
// unique identifier") to the company that made the network card.
type OUI map[string]string

// LoadOUI reads the IEEE MA-L list (oui.csv). The file is optional: if it
// doesn't exist, an empty table is returned and vendors are simply blank.
//
// The file comes from https://standards-oui.ieee.org/oui/oui.csv; the
// Dockerfile downloads it at build time.
//
// Parameters:
//   - path: the CSV file.
//
// Returns:
//   - OUI: the table (empty if the file is missing).
//   - error: non-nil if the file exists but can't be parsed.
func LoadOUI(path string) (OUI, error) {
	out := OUI{}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	if _, err := r.Read(); err == io.EOF { // header; an empty file means "no list"
		return out, nil
	} else if err != nil {
		return out, err
	}
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, err
		}
		if len(rec) >= 3 && len(rec[1]) == 6 {
			out[strings.ToUpper(rec[1])] = strings.TrimSpace(rec[2])
		}
	}
	return out, nil
}

// Vendor returns the maker of a network card.
//
// Parameters:
//   - mac: the address, e.g. "a4:83:e7:12:34:56".
//
// Returns:
//   - string: the company name, or "" if unknown or randomized.
func (o OUI) Vendor(mac string) string {
	key := strings.ToUpper(strings.ReplaceAll(mac, ":", ""))
	if len(key) < 6 {
		return ""
	}
	return o[key[:6]]
}
