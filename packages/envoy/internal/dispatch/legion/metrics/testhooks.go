//go:build testhooks

package metrics

func (k *Kept) Rows() int { return k.rows }

func (k *Kept) Issues() int { return len(k.issues) }
