package approval

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const style = `
body{font:16px/1.45 system-ui,sans-serif;background:#f5f5f4;color:#1c1917;margin:0}
main{max-width:34rem;margin:3rem auto;background:#fff;padding:2rem;border-radius:12px;box-shadow:0 1px 3px rgba(0,0,0,.12)}
h1{font-size:1.3rem;margin:0 0 1rem}
.badge{display:inline-block;font-weight:700;font-size:.85rem;padding:.2rem .6rem;border-radius:6px;margin-bottom:1rem;background:#e7e5e4}
.live{background:#b91c1c;color:#fff}
.summary{font-size:1.1rem;white-space:pre-line;overflow-wrap:anywhere;margin:0 0 1.2rem}
.muted{color:#57534e;font-size:.9rem;overflow-wrap:anywhere}
table{width:100%;border-collapse:collapse;margin:0 0 1.2rem;font-size:.9rem}
th,td{text-align:left;padding:.35rem .5rem .35rem 0;border-top:1px solid #e7e5e4;vertical-align:top}
th{font-weight:600;white-space:nowrap}
td{font-family:ui-monospace,monospace;overflow-wrap:anywhere}
form{display:flex;gap:.6rem;margin:1.4rem 0}
button{flex:1;font:inherit;padding:.7rem 1rem;border-radius:6px;border:1px solid #1c1917;background:#fff;cursor:pointer}
button.primary{background:#1c1917;color:#fff}
ul{padding:0;list-style:none}
li{border-top:1px solid #e7e5e4;padding:.9rem 0}
footer{border-top:1px solid #e7e5e4;margin-top:1.4rem;padding-top:1rem}
a{color:inherit}`

// contentSecurityPolicy allows this one style sheet and no scripts at all.
var contentSecurityPolicy = func() string {
	sum := sha256.Sum256([]byte(style))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
}()

type pageView struct {
	Title, Email, Text string
	// Next is where to go after signing in with another account.
	Next string
	// Again links back to a request the person has to open again.
	Again string
	// Reload re-reads the page until the client has used the approval.
	Reload bool
	CSRF   string
	Req    requestView
	List   []requestView
}

type requestView struct {
	ID, Tool, Summary, Client, ClientHost, Expires string
	Paper, Pending                                 bool
	Args                                           []argView
}

type argView struct{ Name, Value string }

var pages = template.Must(template.New("").Parse(`
{{define "top"}}<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
{{if .Reload}}<meta http-equiv="refresh" content="4">{{end}}
<title>{{.Title}} · Alpaca MCP Server</title>
<style>` + style + `</style></head><body><main>{{end}}

{{define "bottom"}}{{if .Email}}<footer class="muted">Signed in as {{.Email}} ·
<a href="/approvals/sign-in?next={{or .Next "/approvals"}}">Use another account</a></footer>{{end}}
</main></body></html>{{end}}

{{define "badge"}}{{if .Paper}}<span class="badge">PAPER ACCOUNT</span>{{else}}<span class="badge live">LIVE ACCOUNT: REAL MONEY</span>{{end}}{{end}}

{{define "message"}}{{template "top" .}}<h1>{{.Title}}</h1><p>{{.Text}}</p>
{{if .Again}}<p><a href="{{.Again}}">Sign in and open it again</a></p>{{end}}{{template "bottom" .}}{{end}}

{{define "list"}}{{template "top" .}}<h1>{{.Title}}</h1>
{{if .List}}<ul>{{range .List}}<li>{{template "badge" .}}<p class="summary">{{.Summary}}</p>
<p class="muted">{{.Expires}}</p><a href="/approvals/{{.ID}}">Review</a></li>{{end}}</ul>
{{else}}<p>Nothing is waiting. Requests from your apps appear here; reload the page to check again.</p>{{end}}
{{template "bottom" .}}{{end}}

{{define "request"}}{{template "top" .}}<h1>{{.Title}}</h1>
{{with .Req}}{{template "badge" .}}<p class="summary">{{.Summary}}</p>{{end}}
{{if .Text}}<p><strong>{{.Text}}</strong></p>{{end}}
{{if .Req.Pending}}<form method="post" action="/approvals/{{.Req.ID}}">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<button name="decision" value="reject">Reject</button>
<button class="primary" name="decision" value="approve">Approve</button></form>
<p class="muted">{{.Req.Expires}} Approving allows exactly the request below, once.</p>{{end}}
{{with .Req}}<table><tr><th>Tool</th><td>{{.Tool}}</td></tr>
{{range .Args}}<tr><th>{{.Name}}</th><td>{{.Value}}</td></tr>{{end}}</table>
<p class="muted">Requested by <strong>{{.ClientHost}}</strong>{{if ne .Client .ClientHost}} ({{.Client}}){{end}}</p>{{end}}
{{template "bottom" .}}{{end}}
`))

func (w *Web) viewOf(q Request) requestView {
	v := requestView{ID: q.ID, Tool: q.Tool, Summary: q.Summary, Client: q.Client, ClientHost: q.Client,
		Paper: q.Paper, Pending: q.Status == Pending}
	if u, err := url.Parse(q.Client); err == nil && u.Host != "" {
		v.ClientHost = u.Host
	}
	if left := q.ExpiresAt.Sub(w.store.now()); left >= 90*time.Second {
		v.Expires = fmt.Sprintf("Expires in %d minutes.", int(left.Round(time.Minute)/time.Minute))
	} else {
		v.Expires = "Expires in about a minute."
	}
	for name, val := range q.Args {
		v.Args = append(v.Args, argView{showText(name), showValue(val)})
	}
	sort.Slice(v.Args, func(i, j int) bool { return v.Args[i].Name < v.Args[j].Name })
	return v
}

// showText escapes characters that are invisible or could reorder the line,
// so that what is shown is what will be sent.
func showText(s string) string {
	q := strconv.QuoteToASCII(s)
	if q == `"`+s+`"` {
		return s
	}
	return q
}

func showValue(v any) string {
	if s, ok := v.(string); ok {
		return showText(s)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	// Nested values can hide characters too.
	var b strings.Builder
	for _, r := range string(raw) {
		if r < ' ' || r > '~' {
			fmt.Fprintf(&b, "\\u{%x}", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var statusText = map[Status][2]string{
	Pending:   {"Approve this request?", ""},
	Approved:  {"Approved", "Return to your app. If it is still waiting, continue there: the request is sent when the app continues, not before."},
	Rejected:  {"Rejected", "Nothing was sent to Alpaca. Return to your app."},
	Withdrawn: {"No longer needed", "Your app closed this request. Nothing was sent to Alpaca."},
	Used:      {"Done", "Your app has used this approval. Look there for the result."},
	Expired:   {"Expired", "Nothing was sent to Alpaca. Ask your app to try again."},
}

func (w *Web) showRequest(rw http.ResponseWriter, status int, s *session, q Request) {
	t := statusText[q.Status]
	w.render(rw, status, "request", pageView{Title: t[0], Text: t[1], Email: s.name(), Next: "/approvals/" + q.ID,
		CSRF: s.csrf, Req: w.viewOf(q), Reload: q.Status == Approved})
}

func (w *Web) message(rw http.ResponseWriter, status int, title, text, email string) {
	w.render(rw, status, "message", pageView{Title: title, Text: text, Email: email})
}

func (w *Web) render(rw http.ResponseWriter, status int, name string, v pageView) {
	var b bytes.Buffer
	if err := pages.ExecuteTemplate(&b, name, v); err != nil {
		w.logger.Error("approval page", "error", err)
		http.Error(rw, "Internal error. Nothing was decided.", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.WriteHeader(status)
	_, _ = b.WriteTo(rw)
}
