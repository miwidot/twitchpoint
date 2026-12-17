package twitch

import (
	"strings"
	"testing"
)

func TestPrimeQueryInlinesOnlyDigits(t *testing.T) {
	q := primeQuery([]string{"123", "456"})
	if !strings.Contains(q, `c0: user(id: "123")`) || !strings.Contains(q, `c1: user(id: "456")`) {
		t.Fatalf("query missing aliases: %s", q)
	}
	if strings.Contains(strings.ToLower(q), "mutation") || strings.Contains(q, "spend") {
		t.Fatalf("prime query must stay read-only: %s", q)
	}
	if isDigits(`1") { x`) || isDigits("") || !isDigits("42") {
		t.Fatal("isDigits wrong")
	}
}

func TestParsePrimeAvailable(t *testing.T) {
	data := decode(t, `{"currentUser":{"id":"1","hasPrime":true},
		"c0":{"login":"a","self":{"canPrimeSubscribe":true,"primeSubCreditBenefit":{"renewalDate":"2027-01-10T00:00:00Z","willRenew":true},"subscriptionBenefit":null}},
		"c1":null}`)
	st, err := parsePrimeStatus(data, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !st.HasPrime || !st.Available || !st.RenewsAt.IsZero() || !st.WillRenew {
		t.Fatalf("got %+v", st)
	}
}

func TestParsePrimeSpentWithSub(t *testing.T) {
	data := decode(t, `{"currentUser":{"id":"1","hasPrime":true},
		"c0":{"login":"a","self":{"canPrimeSubscribe":false,"primeSubCreditBenefit":{"renewalDate":"2027-01-10T00:00:00Z","willRenew":true},"subscriptionBenefit":null}},
		"c1":{"login":"b","self":{"canPrimeSubscribe":true,"primeSubCreditBenefit":null,"subscriptionBenefit":{"purchasedWithPrime":true,"endsAt":"2027-01-05T12:00:00Z"}}}}`)
	st, err := parsePrimeStatus(data, 2)
	if err != nil {
		t.Fatal(err)
	}
	// c0 is unsubbed and says no, so c1's "true" (already subbed) must not count.
	if st.Available {
		t.Fatalf("should be spent: %+v", st)
	}
	if st.RenewsAt.Day() != 10 {
		t.Fatalf("renewal date lost: %+v", st)
	}
	if len(st.Subs) != 1 || st.Subs[0].Channel != "b" || st.Subs[0].EndsAt.Day() != 5 {
		t.Fatalf("prime sub not found: %+v", st.Subs)
	}
}

func TestParsePrimeNoPrime(t *testing.T) {
	data := decode(t, `{"currentUser":{"id":"1","hasPrime":false},
		"c0":{"login":"a","self":{"canPrimeSubscribe":true,"subscriptionBenefit":null}}}`)
	st, err := parsePrimeStatus(data, 1)
	if err != nil || st.Available || st.HasPrime {
		t.Fatalf("got %+v %v", st, err)
	}
}

func TestParsePrimeNoViewerContext(t *testing.T) {
	data := decode(t, `{"currentUser":{"id":"1","hasPrime":true},"c0":{"login":"a","self":null}}`)
	if _, err := parsePrimeStatus(data, 1); err == nil {
		t.Fatal("expected error when self is null everywhere")
	}
	if _, err := parsePrimeStatus(decode(t, `{"currentUser":null}`), 0); err == nil {
		t.Fatal("expected error without currentUser")
	}
}

// With no channels to ask, a Prime account's credit state is unknown, not "used".
func TestParsePrimeNoChannels(t *testing.T) {
	if _, err := parsePrimeStatus(decode(t, `{"currentUser":{"id":"1","hasPrime":true}}`), 0); err == nil {
		t.Fatal("expected error: credit state unknown without a channel probe")
	}
	st, err := parsePrimeStatus(decode(t, `{"currentUser":{"id":"1","hasPrime":false}}`), 0)
	if err != nil || st.HasPrime || st.Available {
		t.Fatalf("no Prime: got %+v %v", st, err)
	}
}
