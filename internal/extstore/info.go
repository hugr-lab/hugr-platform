package extstore

import (
	"encoding/binary"
	"errors"
)

// Info is what duckdb records beside an installed extension (ExtensionInstallInfo): which repository it came from -
// and so which keys may sign it - its version and the key that signed it.
type Info struct {
	// RepositoryURL is the repository's prefix as the node creates it (the discovery folder's path)
	RepositoryURL  string
	RepositoryName string
	DuckDB         string
	Platform       string
	Name           string
	Version        string
	Fingerprint    string
}

// duckdb's enums, as serialized
const (
	installModeRepository  = 1 // ExtensionInstallMode::REPOSITORY
	repositoryUserProvided = 2 // ExtensionRepositoryType::USER_PROVIDED
	terminator             = 0xFFFF
)

// FullPath is the URL the extension was installed from: the repository's layout for the duckdb version and platform.
func (i Info) FullPath() string {
	return i.RepositoryURL + "/" + i.DuckDB + "/" + i.Platform + "/" + i.Name + ".duckdb_extension.gz"
}

// Bytes are the .info duckdb's BinarySerializer writes for the entry: each field its uint16 id and its LEB128 value or
// length-prefixed text, a field at its default left out, the object's terminator last.
func (i Info) Bytes() []byte {
	var out []byte
	field := func(id uint16) { out = binary.LittleEndian.AppendUint16(out, id) }
	text := func(id uint16, s string) {
		if s == "" {
			return
		}
		field(id)
		out = binary.AppendUvarint(out, uint64(len(s)))
		out = append(out, s...)
	}
	field(100)
	out = binary.AppendUvarint(out, installModeRepository)
	text(101, i.FullPath())
	text(102, i.RepositoryURL)
	text(103, i.Version)
	// 104 etag: none for a file
	field(105)
	out = binary.AppendUvarint(out, repositoryUserProvided)
	text(106, i.RepositoryName)
	text(107, i.Fingerprint)
	return binary.LittleEndian.AppendUint16(out, terminator)
}

// ParseInfo reads a .info's text fields by id, and its repository type.
func ParseInfo(data []byte) (map[uint16]string, uint64, error) {
	fields := map[uint16]string{}
	var repoType uint64
	for i := 0; ; {
		if i+2 > len(data) {
			return nil, 0, errors.New("a .info without its terminator")
		}
		id := binary.LittleEndian.Uint16(data[i:])
		i += 2
		if id == terminator {
			return fields, repoType, nil
		}
		v, n := binary.Uvarint(data[i:])
		if n <= 0 {
			return nil, 0, errors.New("a .info with a broken value")
		}
		i += n
		switch id {
		case 100:
		case 105:
			repoType = v
		default:
			if i+int(v) > len(data) {
				return nil, 0, errors.New("a .info with a text past its end")
			}
			fields[id] = string(data[i : i+int(v)])
			i += int(v)
		}
	}
}
