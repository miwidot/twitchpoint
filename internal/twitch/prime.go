package twitch

import (
	"fmt"
	"strings"
	"time"
)

// Prime sub credit, READ ONLY.
//
// Amazon Prime includes one free channel sub a month. Twitch does not
// renew a Prime sub by itself and does not say clearly when the credit is
// free again, so this reads the state for display. Nothing here spends the
// credit: there is deliberately no spendSubscriptionCredit mutation in this
// codebase, and none should be added.
//
// Field names are the ones twitch.tv's own client asks for
// (currentUser.hasPrime, user.self.canPrimeSubscribe,
// user.self.primeSubCreditBenefit {renewalDate willRenew}). To reproduce:
// open a channel's subscribe dialog on twitch.tv with the browser's
// network tab open. canPrimeSubscribe is answered per channel, so we ask
// about several channels in one request and combine the answers.

// maxPrimeChannels caps how many channels one probe asks about.
const maxPrimeChannels = 8

// PrimeSub is a sub that was paid for with the Prime credit.
type PrimeSub struct {
	Channel string
	EndsAt  time.Time // zero if Twitch sent none
}

// PrimeStatus is the viewer's Prime sub state.
type PrimeStatus struct {
	HasPrime bool
	// Available is true when the free sub credit can be spent now.
	Available bool
	// RenewsAt is when a spent credit comes back. Zero if unknown or not
	// spent.
	RenewsAt  time.Time
	WillRenew bool
	// Subs are the Prime subs found among the channels asked about. Twitch
	// has no "list my subs" field we know works, so a Prime sub on a
	// channel Twitchpoint doesn't track won't show here.
	Subs []PrimeSub
}

// GetPrimeStatus reads the Prime sub state, asking canPrimeSubscribe about
// the given channel IDs (numeric). Pass channels the viewer actually
// watches: a channel that can't take subs always answers false.
func (g *GQLClient) GetPrimeStatus(channelIDs []string) (PrimeStatus, error) {
	ids := make([]string, 0, maxPrimeChannels)
	for _, id := range channelIDs {
		if isDigits(id) {
			ids = append(ids, id)
		}
		if len(ids) == maxPrimeChannels {
			break
		}
	}
	resp, err := g.do(&GQLRequest{Query: primeQuery(ids)})
	if err != nil {
		return PrimeStatus{}, fmt.Errorf("prime status: %w", err)
	}
	return parsePrimeStatus(resp.Data, len(ids))
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// primeQuery builds one query with an aliased user(id:) block per channel.
// IDs are checked to be digits before they get here, so inlining is safe.
func primeQuery(ids []string) string {
	var b strings.Builder
	b.WriteString("query { currentUser { id hasPrime }")
	for i, id := range ids {
		fmt.Fprintf(&b, ` c%d: user(id: "%s") { login self { canPrimeSubscribe`+
			` primeSubCreditBenefit { renewalDate willRenew }`+
			` subscriptionBenefit { purchasedWithPrime endsAt } } }`, i, id)
	}
	b.WriteString(" }")
	return b.String()
}

// parsePrimeStatus combines the per-channel answers.
//
// Available: some channel the viewer is NOT subscribed to answers
// canPrimeSubscribe=true. A channel they are subbed to is ignored for this,
// because Twitch may answer false there just because of the existing sub.
// If every channel asked about is already subbed, any true answer counts.
func parsePrimeStatus(data map[string]interface{}, n int) (PrimeStatus, error) {
	me, ok := data["currentUser"].(map[string]interface{})
	if !ok {
		return PrimeStatus{}, fmt.Errorf("no currentUser in response (token not accepted?)")
	}
	var st PrimeStatus
	st.HasPrime, _ = me["hasPrime"].(bool)

	var freeYes, subbedYes, unsubbed, answered bool
	for i := 0; i < n; i++ {
		u, ok := data[fmt.Sprintf("c%d", i)].(map[string]interface{})
		if !ok {
			continue // channel gone or banned
		}
		self, ok := u["self"].(map[string]interface{})
		if !ok {
			continue
		}
		answered = true
		can, _ := self["canPrimeSubscribe"].(bool)

		if cb, ok := self["primeSubCreditBenefit"].(map[string]interface{}); ok && st.RenewsAt.IsZero() {
			if s, ok := cb["renewalDate"].(string); ok {
				st.RenewsAt, _ = time.Parse(time.RFC3339, s)
			}
			st.WillRenew, _ = cb["willRenew"].(bool)
		}

		sub, subbed := self["subscriptionBenefit"].(map[string]interface{})
		if subbed {
			if can {
				subbedYes = true
			}
			if p, _ := sub["purchasedWithPrime"].(bool); p {
				ps := PrimeSub{}
				ps.Channel, _ = u["login"].(string)
				if s, ok := sub["endsAt"].(string); ok {
					ps.EndsAt, _ = time.Parse(time.RFC3339, s)
				}
				st.Subs = append(st.Subs, ps)
			}
		} else {
			unsubbed = true
			if can {
				freeYes = true
			}
		}
	}
	if !answered && (n > 0 || st.HasPrime) {
		// No channel answered (or none was asked), so canPrimeSubscribe
		// was never read: "available" can't be told from "used". Report
		// unknown rather than "used". Without Prime there is nothing to
		// tell apart, so that answer stands.
		return PrimeStatus{}, fmt.Errorf("no channel answered with viewer data (self is null or no channels)")
	}
	st.Available = st.HasPrime && (freeYes || (!unsubbed && subbedYes))
	if st.Available {
		// A renewal date only means something while the credit is spent.
		st.RenewsAt = time.Time{}
	}
	return st, nil
}
