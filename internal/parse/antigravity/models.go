package antigravity

import (
	"database/sql"
	"strconv"
)

// generation is a gen_metadata row's account of one model call.
type generation struct {
	usage    message
	lastStep int
}

// models names the model of each generation. Steps carry the usage of nearly
// all of them but only a model number, which several model ids can share, so
// the ids come from gen_metadata.
type models struct {
	byID     map[string]string
	byNumber map[uint64]string
	last     string
	// unlisted holds the generations no step has claimed yet, by id.
	unlisted map[string]generation
}

// maxGenerationRow bounds the gen_metadata rows worth reading. A row can carry
// the whole context the model was sent, over 100 MB of it with images; the
// model numbers name those rows' models.
const maxGenerationRow = 4 << 20

func readModels(tx *sql.Tx) (models, error) {
	m := models{byID: map[string]string{}, byNumber: map[uint64]string{}, unlisted: map[string]generation{}}
	rows, err := tx.Query("SELECT data FROM gen_metadata WHERE length(data) <= ? ORDER BY idx", maxGenerationRow)
	if err != nil {
		return m, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var data sql.RawBytes
		if err := rows.Scan(&data); err != nil {
			return m, err
		}
		gen := message(data).at(1)
		usage, id := message(append([]byte(nil), gen.at(17, 2)...)), gen.str(19)
		key := generationID(usage)
		if key == "" {
			// A generation that never got a response, and cost nothing.
			continue
		}
		if id != "" {
			m.byID[key] = id
			if n, ok := usage.num(1); ok {
				m.byNumber[n] = id
			}
			m.last = id
		}
		m.unlisted[key] = generation{usage: usage, lastStep: lastStep(gen)}
	}
	return m, rows.Err()
}

func lastStep(gen message) int {
	step := -1
	gen.each(func(_ uint64, kv []byte) bool {
		if message(kv).str(1) != "last_step_index" {
			return true
		}
		if n, err := strconv.Atoi(message(kv).str(2)); err == nil {
			step = n
		}
		return false
	}, 20)
	return step
}

func (m models) of(usage message) string {
	if id := m.byID[generationID(usage)]; id != "" {
		return id
	}
	if n, ok := usage.num(1); ok && m.byNumber[n] != "" {
		return m.byNumber[n]
	}
	return m.last
}
