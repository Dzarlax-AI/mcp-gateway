package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"mcp-gateway/internal/config"
)

var errInvalidStrictJSON = errors.New("invalid JSON")

// rejectDuplicateJSONKeys validates one JSON value and rejects repeated object
// keys at every depth. Repeated values in arrays remain valid JSON.
func rejectDuplicateJSONKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if config.RejectDuplicateKeys(decoder) != nil {
		return errInvalidStrictJSON
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errInvalidStrictJSON
	}
	return nil
}
