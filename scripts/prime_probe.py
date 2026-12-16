# Read-only probe: checks whether Twitch answers the Prime sub-credit fields
# for the Android-app token in ~/config.json. Prints no token. Run on the Pi.
import json, os, glob, urllib.request
cfg = next((p for p in [os.path.expanduser("~/config.json")] + glob.glob(os.path.expanduser("~/*/config.json")) if os.path.exists(p)), None)
tok = json.load(open(cfg))["auth_token"]
H = {"Client-Id": "kd1unb4b3q4t58fwlpcbzcbnm76a8fp", "Authorization": "OAuth " + tok, "Content-Type": "application/json",
     "User-Agent": "Dalvik/2.1.0 (Linux; U; Android 16; SM-S911B Build/TP1A.220624.014) tv.twitch.android.app/25.3.0/2503006"}
S = "self { canPrimeSubscribe primeSubCreditBenefit { renewalDate willRenew } subscriptionBenefit { tier purchasedWithPrime endsAt renewsAt } }"
Q = {
 "1_me": "query { currentUser { login hasPrime } }",
 "2_shroud": 'query { user(login:"shroud") { login ' + S + " } }",
 "3_gdq": 'query { user(login:"gamesdonequick") { login ' + S + " } }",
 "4_mysubs": "query { currentUser { subscriptionBenefits(first:50) { edges { node { tier purchasedWithPrime endsAt renewsAt user { login } } } } } }",
}
for k, q in Q.items():
    r = urllib.request.Request("https://gql.twitch.tv/gql", json.dumps({"query": q}).encode(), H)
    try: print(k, urllib.request.urlopen(r, timeout=15).read().decode()[:1500])
    except Exception as e: print(k, "FAILED", e)
