package main

import (
	"fmt"
	"strings"
)

func checkoutBrand(name string) string {
	brand := strings.SplitN(name, "-", 2)[0]
	if strings.EqualFold(brand, "NexrayVPN") {
		return "Nexray VPN"
	}
	return brand
}

func isShadowGo(slug, name string) bool {
	return strings.HasPrefix(slug, "shadowgovpn-") || strings.HasPrefix(slug, "shadowgo-") || strings.EqualFold(checkoutBrand(name), "ShadowGoVPN")
}
func billingCycle(n int, period string) string {
	if n == 1 {
		return "Every " + period
	}
	return fmt.Sprintf("Every %d %ss", n, period)
}
func checkoutDisplay(p product, subscribe bool, scheme string) map[string]any {
	amount := p.Amount
	cycle := "One-time payment"
	selected := !subscribe
	regular, discount := amount, 0
	hasOffer := false
	for _, pl := range p.Plans {
		if pl.FirstDiscount > 0 {
			hasOffer = true
		}
	}
	if subscribe {
		amount = 0
		cycle = "Select a billing cycle"
		for _, pl := range p.Plans {
			if pl.Scheme == scheme || (scheme == "" && len(p.Plans) == 1) {
				regular, discount = pl.Amount, pl.FirstDiscount
				amount = firstPaymentAmount(pl.Amount, pl.FirstDiscount)
				cycle = billingCycle(pl.Interval, pl.Period)
				selected = true
				break
			}
		}
	}
	return map[string]any{"Brand": checkoutBrand(p.Name), "Nexray": strings.HasPrefix(p.Slug, "nexrayvpn-"), "Shadow": isShadowGo(p.Slug, p.Name), "Amount": amount, "Cycle": cycle, "Selected": selected, "Regular": regular, "Discount": discount, "Savings": regular - amount, "HasOffer": subscribe && hasOffer}
}
