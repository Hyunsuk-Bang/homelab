package proxmox

import (
	"fmt"
	"strings"
)

type PVEBool bool

func (b *PVEBool) UnmarshalJSON(data []byte) error {
	switch strings.Trim(string(data), `"`) {
	case "1", "true":
		*b = true
	case "0", "false", "", "null":
		*b = false
	default:
		return fmt.Errorf("invalid Proxmox boolean: %s", data)
	}
	return nil
}
