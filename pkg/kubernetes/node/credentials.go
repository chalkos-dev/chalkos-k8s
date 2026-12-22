package node

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/chalkos-dev/chalkos/pkg/materials"
)

// credentialPrefix is the prefix of each file of a granted material in a unit's credentials. chalkd
// grants the materials with LoadCredential=material:DIR, and systemd then calls each file of DIR
// material_<file>.
const credentialPrefix = "material_"

// ReadGranted reads the material with the name from the credentials directory dir, where chalkd
// grants its files as material_<name>.<file>. The error wraps fs.ErrNotExist if the unit has not
// been granted the material, or if dir is empty, as outside a unit.
func ReadGranted(dir, name string) (materials.Files, error) {
	if dir == "" {
		return materials.Files{}, fmt.Errorf("material %s: no credentials directory: %w", name, fs.ErrNotExist)
	}
	var f materials.Files
	found := false
	for file, field := range map[string]*[]byte{
		"cert.pem": &f.Cert, "key.pem": &f.Key, "pub.pem": &f.Public, "value": &f.Value, "key": &f.KeyBytes,
		"accepted.pem": &f.Accepted, "accepted.json": &f.Accepted, "cross.pem": &f.Cross,
	} {
		data, err := os.ReadFile(filepath.Join(dir, credentialPrefix+name+"."+file))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return materials.Files{}, err
		}
		*field, found = data, true
	}
	if data, err := os.ReadFile(filepath.Join(dir, credentialPrefix+name+".name")); err == nil {
		f.Name, found = string(data), true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return materials.Files{}, err
	}
	if !found {
		return materials.Files{}, fmt.Errorf("material %s: %w", name, fs.ErrNotExist)
	}
	return f, nil
}
