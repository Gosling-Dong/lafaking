package deliver

import "encoding/json"

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
func jsonMarshal(v any) ([]byte, error)   { return json.Marshal(v) }
func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
