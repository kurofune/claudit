package provider

import (
	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/parse/antigravity"
	"github.com/kurofune/claudit/v2/internal/parse/codex"
)

// FindToolUseDetail reads back the whole input and output of one tool call
// from the log at path, which the provider named wrote; found is false when
// the log holds no such call.
func FindToolUseDetail(name, path, id string) (d parse.ToolUseDetail, found bool, err error) {
	if name == parse.ProviderAntigravity {
		return antigravity.FindToolUseDetail(path, id)
	}
	f, err := OpenLog(path)
	if err != nil {
		return d, false, err
	}
	defer func() { _ = f.Close() }()
	if name == parse.ProviderCodex {
		d, found = codex.FindToolUseDetail(f, id)
	} else {
		d, found = parse.FindToolUseDetail(f, id)
	}
	return d, found, nil
}

// FindTexts reads back the whole text of what want names from the log at
// path, which the provider named wrote.
func FindTexts(name, path string, want parse.TextRequest) (parse.FullTexts, error) {
	if name == parse.ProviderAntigravity {
		return antigravity.FindTexts(path, want)
	}
	f, err := OpenLog(path)
	if err != nil {
		return parse.NewFullTexts(), err
	}
	defer func() { _ = f.Close() }()
	if name == parse.ProviderCodex {
		return codex.FindTexts(f, path, want), nil
	}
	return parse.FindTexts(f, want), nil
}
