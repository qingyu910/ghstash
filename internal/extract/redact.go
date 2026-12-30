package extract

import "github.com/qingyu910/ghstash/internal/netx"

func redactText(s string) string {
	return netx.DefaultRedact(s)
}
