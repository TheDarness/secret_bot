// Package logsafe — маскування ідентифікаторів для журналів (Zero-Leakage Logging).
package logsafe

import "strconv"

// MaskUserID: 123456789 -> "123***".
func MaskUserID(id int64) string {
	s := strconv.FormatInt(id, 10)
	if len(s) <= 3 {
		return "***"
	}
	return s[:3] + "***"
}
