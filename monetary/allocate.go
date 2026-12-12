package monetary

import (
	"fmt"
	"math/big"
	"sort"
)

// Remainder says which parts receive the minor units a division cannot share
// evenly. Allocate and Split take one; the zero Remainder is not a policy and
// is refused with ErrInvalidRemainder. Each policy is deterministic: the same
// input always gives the same parts.
type Remainder struct {
	kind  remainderKind
	index int
}

type remainderKind uint8

const (
	remainderToPart remainderKind = iota + 1
	remainderInOrder
	remainderLargest
)

// RemainderToPart gives the whole remainder to the part at index (the first
// instalment, the seller, the house). That part must have a ratio above zero.
func RemainderToPart(index int) Remainder { return Remainder{kind: remainderToPart, index: index} }

// RemainderInOrder gives one minor unit to each part in the order of the list,
// until the remainder is gone.
func RemainderInOrder() Remainder { return Remainder{kind: remainderInOrder} }

// RemainderLargest gives one minor unit to each part by the size of what its
// exact share lost to truncation, largest first (the largest remainder method);
// parts that tie take it in the order of the list.
func RemainderLargest() Remainder { return Remainder{kind: remainderLargest} }

// Allocate divides m in proportion to ratios and returns one part per ratio,
// in order. The parts always add up to m: what the proportions cannot share
// evenly goes where the policy says. A part with ratio zero gets zero and
// never receives remainder. Ratios are not negative and at least one is above
// zero; m may be negative, and then the parts are negative or zero.
func (m Money) Allocate(ratios []int64, policy Remainder) ([]Money, error) {
	if m.cur == nil {
		return nil, fmt.Errorf("allocate: %w", ErrNoCurrency)
	}
	if policy.kind < remainderToPart || policy.kind > remainderLargest {
		return nil, fmt.Errorf("allocate: %w", ErrInvalidRemainder)
	}
	if len(ratios) == 0 {
		return nil, fmt.Errorf("allocate: %w: no ratios", ErrInvalidRatio)
	}
	total := new(big.Int)
	for i, r := range ratios {
		if r < 0 {
			return nil, fmt.Errorf("allocate: %w: ratio %d is negative", ErrInvalidRatio, i)
		}
		total.Add(total, big.NewInt(r))
	}
	if total.Sign() == 0 {
		return nil, fmt.Errorf("allocate: %w: every ratio is zero", ErrInvalidRatio)
	}
	if policy.kind == remainderToPart && (policy.index < 0 || policy.index >= len(ratios) || ratios[policy.index] == 0) {
		return nil, fmt.Errorf("allocate: %w: part %d cannot take the remainder", ErrInvalidRemainder, policy.index)
	}

	// Each share is truncated toward zero, so the remainder has the sign of m
	// and is smaller, in units, than the number of parts with a ratio.
	amount := big.NewInt(m.minor)
	shares := make([]int64, len(ratios))
	lost := make([]*big.Int, len(ratios)) // |amount*ratio mod total|: what truncation took from the part
	given := new(big.Int)
	for i, r := range ratios {
		if r == 0 {
			lost[i] = new(big.Int)
			continue
		}
		q, rem := new(big.Int).QuoRem(new(big.Int).Mul(amount, big.NewInt(r)), total, new(big.Int))
		shares[i] = q.Int64() // |q| <= |amount|
		lost[i] = rem.Abs(rem)
		given.Add(given, q)
	}
	left := new(big.Int).Sub(amount, given).Int64()
	unit := int64(1)
	if left < 0 {
		unit, left = -1, -left
	}

	switch policy.kind {
	case remainderToPart:
		shares[policy.index] += unit * left
	case remainderInOrder, remainderLargest:
		order := make([]int, 0, len(ratios))
		for i, r := range ratios {
			if r > 0 {
				order = append(order, i)
			}
		}
		if policy.kind == remainderLargest {
			sort.SliceStable(order, func(a, b int) bool { return lost[order[a]].Cmp(lost[order[b]]) > 0 })
		}
		for i := int64(0); i < left; i++ {
			shares[order[i]] += unit
		}
	}

	parts := make([]Money, len(shares))
	for i, s := range shares {
		parts[i] = Money{minor: s, cur: m.cur}
	}
	return parts, nil
}

// Split divides m into n equal parts that add up to m; the minor units that do
// not divide evenly go where the policy says. It is Allocate with n ratios of 1.
func (m Money) Split(n int, policy Remainder) ([]Money, error) {
	if n <= 0 {
		if m.cur == nil {
			return nil, fmt.Errorf("split: %w", ErrNoCurrency)
		}
		return nil, fmt.Errorf("split: %w: %d parts", ErrInvalidRatio, n)
	}
	ratios := make([]int64, n)
	for i := range ratios {
		ratios[i] = 1
	}
	return m.Allocate(ratios, policy)
}
