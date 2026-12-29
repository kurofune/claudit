// Package srchash names a version of some Go sources by their content, so
// data they produced can be told apart from data another version produced
// without anyone remembering to bump a number.
package srchash

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"strings"
)

// Of hashes every non-test Go file at the root of each fsys.
func Of(fsyss ...fs.FS) string {
	h := sha256.New()
	for _, fsys := range fsyss {
		names, err := fs.Glob(fsys, "*.go")
		if err != nil {
			panic(err)
		}
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			b, err := fs.ReadFile(fsys, name)
			if err != nil {
				panic(err)
			}
			h.Write([]byte(name))
			h.Write(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}
