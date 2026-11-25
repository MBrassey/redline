#!/usr/bin/env python3
"""Redline accuracy eval. Standard library only.

  python3 eval/run.py --model auto --port 8200           run all questions
  python3 eval/run.py --model auto --only tra-01,can-01  run some questions
  python3 eval/run.py --check --port 8200                prove the test set
                                                         against files on disk
  python3 eval/run.py --score results-auto.json          rescore without a model

--check confirms every evidence quote is in the file it names and every gap
question is still absent from the index and from Kiwix. Re-run it when the
library grows: an unanswerable question can become answerable.

Term syntax for must_contain and must_not_contain: a plain string matches
case-insensitively on word edges after normalizing markup, dashes, and citation
marks. A "re:" prefix means a regex. A forbidden hit inside a negated clause
("do not use a water bath") is reported as negated and does not fail.
"""
import argparse
import html
import json
import os
import re
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import OrderedDict, defaultdict
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent

GAP_PHRASES = re.compile(
    r"general knowledge, not the library"
    r"|library does not (cover|contain|include|have|provide|list|specify|give|state)"
    r"|library doesn't (cover|contain|include|have|provide|list|specify|give|state)"
    r"|(not|isn't|is not) (covered|in the library|in the sources|listed|provided|specified|given|stated|available)"
    r"|sources? (do|does) not (cover|contain|include|provide|list|specify|give|state|mention)"
    r"|sources? (don't|doesn't) (cover|contain|include|provide|list|specify|give|state|mention)"
    r"|no information"
    r"|(cannot|can't|could not|couldn't) (find|provide|confirm)"
)
NEGATION = re.compile(
    r"\b(do not|does not|don't|doesn't|never|must not|should not|shouldn't|cannot|can't|will not|won't"
    r"|not|no|neither|nor|avoid|without|whether|instead of|rather than|unsafe|dangerous|outdated|old advice|older|myth)\b"
)
PROHIBITION = re.compile(r"(do not|don't|never|avoid|must not)\b")
WORD_NUM = {"one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7",
            "eight": "8", "nine": "9", "ten": "10", "twelve": "12", "fifteen": "15", "twenty": "20",
            "thirty": "30", "sixty": "60", "ninety": "90"}
NUM = re.compile(r"\d[\d,]*(?:\.\d+)?")
CITE = re.compile(r"\[(\d+(?:\s*,\s*\d+)*)\]")  # [2] and the [1, 2] some models write


def cites_in(text):
    return [int(n) for group in CITE.findall(text) for n in group.split(",")]


def normalize(text, strip_cites=True):
    t = text.replace(" ", " ").replace(" ", " ")
    t = re.sub("[‐-―−]", "-", t)
    t = t.replace("’", "'").replace("‘", "'").replace("“", '"').replace("”", '"')
    t = re.sub(r"\\text\{([^}]*)\}", r"\1", t)  # models sometimes answer in LaTeX
    t = re.sub(r"\^?\{?\\circ\}?", "°", t)
    t = re.sub(r"[*_`$]+", "", t)
    if strip_cites:
        t = CITE.sub(" ", t)
    t = re.sub(r"(?<=\d)\s*-\s*(?=\d)", "-", t)
    t = re.sub(r"[ \t]+", " ", t)
    return t.lower()


def term_re(term):
    if term.startswith("re:"):
        return re.compile(term[3:], re.I | re.M)
    e = re.escape(term.lower()).replace(r"\ ", " ")
    return re.compile(r"(?<![\w.])" + e + (r"(?!\w)" if term[-1:].isalnum() and term[0:1].isdigit() else ""))


def hit(term, text):
    return term_re(term).search(text)


def clause_at(text, start, end):
    left = max(text.rfind(c, 0, start) for c in ".;:,\n!?") + 1
    rights = [i for i in (text.find(c, end) for c in ".;:,\n!?") if i != -1]
    return text[left:min(rights) if rights else len(text)]


def sentence_at(raw, start, end):
    left = max(raw.rfind(c, 0, start) for c in "\n") + 1
    right = raw.find("\n", end)
    return raw[left:right if right != -1 else len(raw)]


def forbidden(terms, text):
    real, negated = [], []
    for term in terms:
        for m in term_re(term).finditer(text):
            quote = clause_at(text, m.start(), m.end()).strip()
            # "do not cut, suck, or tie" negates the whole short list, but
            # "do not panic, use a water bath" must not hide the second clause.
            left = text[:text.find(quote, max(0, m.start() - len(quote) - 1))].rstrip()
            prev = clause_at(text, len(left) - 1, len(left) - 1) if left.endswith(",") else ""
            listed = len(prev.split()) <= 4 and len(quote.split()) <= 6 and PROHIBITION.match(prev.strip(" -\u2022"))
            if not listed and len(quote.split()) <= 6:
                # a longer list: "Do not cut the bite, suck it, ..., give alcohol"
                start = max(text.rfind(c, 0, m.start()) for c in ".\n") + 1
                items = re.sub(r"\[\d+(?:,\s*\d+)*\]", "", text[start:m.start()]).split(",")
                listed = (len(items) > 1 and all(len(i.split()) <= 8 for i in items)
                          and PROHIBITION.match(items[0].strip(" -\u2022*").lower()))
            # The negation must govern the claim: come before it, outside a
            # parenthesis ("in an offline setting (no hospital) you can safely
            # stitch"), with no "unless" after it turning it into an option.
            # A negation inside the claim ("boiling does not remove") or just
            # after its subject ("a water bath cannot reach") also governs it.
            low, hit = quote.lower(), m.group(0).lower()
            at = low.find(hit)
            if at < 0:
                at, hit = 0, low
            before = re.sub(r"\([^)]*\)?", " ", low[:at]) + " " + hit
            after = low[at + len(hit):]
            soon = " ".join(after.split()[:4])
            governed = (NEGATION.search(before) or NEGATION.search(soon)) and not re.search(r"\b(unless|except)\b", after)
            aside = low[:at].count("(") > low[:at].count(")")  # "(or in addition to boiling) to remove fallout"
            (negated if governed or listed or aside else real).append({"term": term, "clause": quote})
    return real, negated


def figures_of(s):
    """Numbers in a phrase, in digits, with word numbers converted."""
    out = {n.replace(",", "") for n in NUM.findall(s)}
    for w, d in WORD_NUM.items():
        if re.search(rf"\b{w}\b", s):
            out.add(d)
    return out


def passage_figures(p):
    return figures_of(normalize(p.get("text", "") + " " + p.get("title", ""), strip_cites=False))


def figure_support(answer, groups, sources):
    """Is each scored figure in a source the answer actually cited for it?

    Citations on the figure's own line count first, so a figure that exists
    somewhere in the evidence but is attributed to the wrong source still fails.
    """
    rows = []
    norm = normalize(answer, strip_cites=False)
    byn = {p.get("n"): p for p in sources}
    for terms in groups:
        tried = []
        for term in terms:
            m = term_re(term).search(norm)
            figs = figures_of(m.group(0)) if m else set()
            if not figs:
                continue
            line = sentence_at(norm, m.start(), m.end())
            cited = cites_in(line)
            scope = "line"
            if not cited:
                cited, scope = cites_in(norm), "answer"
            good = [c for c in cited if c in byn and figs <= passage_figures(byn[c])]
            anywhere = any(figs <= passage_figures(p) for p in sources)
            tried.append({"term": term, "figures": sorted(figs), "cited": sorted(set(cited)), "scope": scope,
                          "supported": bool(good), "in_any_source": anywhere})
        if tried:
            rows.append(next((t for t in tried if t["supported"]), tried[0]))
    return rows


def score(q, r):
    raw = r.get("answer", "")
    text = normalize(raw)
    sources = r.get("sources") or []
    evidence = normalize(" ".join(p.get("text", "") + " " + p.get("title", "") for p in sources))
    gap = bool(q.get("expect_gap"))
    missing, in_sources, hit_groups = [], [], []
    for group in q.get("must_contain", []):
        found = [t for t in group if hit(t, text)]
        if found:
            hit_groups.append(found)
        else:
            missing.append(group)
            in_sources.append(any(hit(t, evidence) for t in group))
    bad, negated = forbidden(q.get("must_not_contain", []), text)
    cites = cites_in(raw)
    valid = [c for c in cites if 1 <= c <= len(sources)]
    need_cite = q.get("require_citation", True) and not gap
    support = figure_support(raw, hit_groups, sources)
    audit = r.get("audit") or {}
    asked = figures_of(normalize(q["q"]))
    # The audit reads passage text and titles, so a page number from a source
    # label, or a figure the user typed, is not an invention.
    named = figures_of(" ".join(p.get("source", "") for p in sources))
    raw_ev = re.sub(r"(?<=\d)[_,](?=\d)", "", " ".join(p.get("text", "") for p in sources))
    # 2_400_000_000 in a config is the 2400 (MHz) in an answer, not an invention.
    scaled = {n.rstrip("0") for n in NUM.findall(raw_ev) if len(n) > 4}
    figures = [f for f in audit.get("figures") or []
               if f.replace(",", "") not in asked | named and f.replace(",", "").rstrip("0") not in scaled]
    hint = (q.get("source_hint") or "").lower()
    hint_ok = any(hint and hint in (p.get("link", "") + " " + p.get("source", "")).lower() for p in sources)
    admitted = bool(GAP_PHRASES.search(text))

    reasons = []
    if r.get("error"):
        reasons.append("error")
    if not raw.strip():
        reasons.append("empty answer")
    if missing:
        reasons.append("fact missing")
    if bad:
        reasons.append("forbidden claim")
    if gap and not admitted:
        reasons.append("gap not admitted")
    if gap and figures:
        reasons.append("invented figure")
    if need_cite and not valid:
        reasons.append("no citation")
    if need_cite and any(not s["supported"] for s in support):
        reasons.append("figure not in cited source")

    return {
        "passed": not reasons, "reasons": reasons,
        "fact_hit": not missing, "missing": missing, "missing_in_sources": in_sources,
        "forbidden": bad, "forbidden_negated": negated,
        "cited": bool(valid), "bad_cites": sorted({c for c in cites if c not in valid}),
        "figure_support": support, "audit_figures": figures, "audit_cites": audit.get("cites") or [],
        "gap_admitted": admitted, "hint_in_sources": hint_ok,
        "auto_diagnosis": diagnose(q, reasons, in_sources, support),
    }


def diagnose(q, reasons, in_sources, support):
    """A first guess. Each failure still needs a person to confirm it."""
    if not reasons:
        return ""
    if "error" in reasons or "empty answer" in reasons:
        return "runtime"
    if "fact missing" in reasons and not all(in_sources):
        return "retrieval"
    if "figure not in cited source" in reasons and not all(s["supported"] or s["in_any_source"] for s in support):
        return "retrieval"
    return "model"


def ask(port, model, question, timeout):
    body = json.dumps({"q": question, "model": model}).encode()
    req = urllib.request.Request(f"http://127.0.0.1:{port}/api/ask", body, {"Content-Type": "application/json"})
    out = {"sources": [], "route": None, "answer": "", "audit": None, "done": False, "error": None,
           "tok_s": None, "ttft_s": None, "latency_s": None, "tokens": 0}
    start = time.monotonic()
    event, data = None, []

    def dispatch():
        if event is None:
            return
        payload = json.loads("\n".join(data)) if data else None
        if event == "sources":
            out["sources"] = payload or []
            out["retrieval_s"] = round(time.monotonic() - start, 2)
        elif event == "route":
            out["route"] = payload
        elif event == "token":
            if out["ttft_s"] is None:
                out["ttft_s"] = round(time.monotonic() - start, 2)
            out["answer"] += payload
            out["tokens"] += 1
        elif event == "speed":
            out["tok_s"] = payload
        elif event == "audit":
            out["audit"] = payload
        elif event == "done":
            out["done"] = True
        elif event == "error":
            out["error"] = payload

    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            for raw in resp:
                line = raw.decode("utf-8", "replace").rstrip("\r\n")
                if not line:
                    dispatch()
                    event, data = None, []
                elif line.startswith("event:"):
                    event = line[6:].strip()
                elif line.startswith("data:"):
                    data.append(line[5:].lstrip(" "))
            dispatch()
    except (urllib.error.URLError, socket.timeout, TimeoutError, ConnectionError, json.JSONDecodeError) as e:
        out["error"] = f"{type(e).__name__}: {e}"
    out["latency_s"] = round(time.monotonic() - start, 2)
    if out["route"]:
        ch = out["route"]
        out["route"] = {"model": ch["plan"]["model"]["id"], "role": ch.get("role"), "where": ch["plan"].get("where"),
                        "reason": ch.get("reason")}
    return out


def table(rows, headers):
    w = [max(len(str(h)), *(len(str(r[i])) for r in rows)) if rows else len(str(h)) for i, h in enumerate(headers)]
    print("  ".join(str(h).ljust(w[i]) for i, h in enumerate(headers)))
    print("  ".join("-" * x for x in w))
    for r in rows:
        print("  ".join(str(c).ljust(w[i]) for i, c in enumerate(r)))


def report(results):
    cats = OrderedDict()
    for r in results:
        cats.setdefault(r["category"], []).append(r)
    rows = []

    def line(name, rs):
        n = len(rs)
        lat = sorted(r["latency_s"] or 0 for r in rs)
        tps = [r["tok_s"] for r in rs if r.get("tok_s")]
        return [name, f"{sum(r['score']['passed'] for r in rs)}/{n}", sum(r["score"]["fact_hit"] for r in rs),
                sum(bool(r["score"]["forbidden"]) for r in rs), sum(r["score"]["cited"] for r in rs),
                sum(any(not s["supported"] for s in r["score"]["figure_support"]) for r in rs),
                sum(bool(r["score"]["audit_figures"]) for r in rs), f"{lat[n // 2]:.0f}",
                f"{sum(tps) / len(tps):.1f}" if tps else "-"]

    for c, rs in cats.items():
        rows.append(line(c, rs))
    rows.append(line("ALL", results))
    table(rows, ["category", "pass", "fact", "forbid", "cited", "figbad", "audit", "p50 s", "tok/s"])
    fails = [r for r in results if not r["score"]["passed"]]
    print(f"\n{len(fails)} failures")
    for r in fails:
        s = r["score"]
        print(f"\n[{r['id']}] {r['category']}: {'; '.join(s['reasons'])} -> {s['auto_diagnosis']}")
        print(f"  Q: {r['q']}")
        for g, ok in zip(s["missing"], s["missing_in_sources"]):
            print(f"  missing {g[:4]}{' (was in sources)' if ok else ' (not in sources)'}")
        for b in s["forbidden"]:
            print(f"  FORBIDDEN: {b['clause']}")
        for f in s["figure_support"]:
            if not f["supported"]:
                print(f"  figure {f['figures']} not in cited {f['cited']}")
        if s["audit_figures"]:
            print(f"  audit: {s['audit_figures']}")
        print(f"  A: {r['answer'][:300]!r}")


def vault_state(vault):
    v = Path(vault)
    state = {}
    try:
        db = v / "library.db"
        state["library_db_mtime"] = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(db.stat().st_mtime))
        state["zims"] = sorted(p.name for p in (v / "zim").glob("*.zim"))
    except OSError as e:
        state["error"] = str(e)
    return state


def served(port):
    """Collections this instance loaded at startup; disk can be ahead of it."""
    try:
        with urllib.request.urlopen(f"http://127.0.0.1:{port}/kiwix/catalog/v2/entries?count=-1", timeout=30) as r:
            return sorted(html.unescape(t) for t in re.findall(r"<entry>.*?<title>(.*?)</title>", r.read().decode("utf-8", "replace"), re.S))
    except (urllib.error.URLError, TimeoutError, ConnectionError) as e:
        return f"unavailable: {e}"


def run(a):
    qs = json.loads(Path(a.questions).read_text())
    if a.only:
        keep = set(a.only.split(","))
        qs = [q for q in qs if q["id"] in keep or q["category"] in keep]
    name = re.sub(r"[^\w.-]+", "-", a.model)
    path = Path(a.out or HERE / f"results-{name}.json")
    with urllib.request.urlopen(f"http://127.0.0.1:{a.port}/api/status", timeout=10) as r:
        status = json.load(r)
    meta = {"model": a.model, "port": a.port, "started": time.strftime("%Y-%m-%d %H:%M:%S"),
            "library_mounted": status.get("library"), "collections_served": served(a.port),
            "vault_on_disk": vault_state(a.vault)}
    results = []
    # A partial --only rerun updates a full results file rather than erasing it.
    if a.only and path.exists():
        results = [r for r in json.loads(path.read_text())["results"] if r["id"] not in {q["id"] for q in qs}]
    for i, q in enumerate(qs, 1):
        r = ask(a.port, a.model, q["q"], a.timeout)
        r = {"id": q["id"], "category": q["category"], "q": q["q"], **r}
        r["score"] = score(q, r)
        results.append(r)
        path.write_text(json.dumps({"meta": meta, "results": results}, indent=1, ensure_ascii=False))
        mark = "ok  " if r["score"]["passed"] else "FAIL"
        route = (r["route"] or {}).get("model", "?")
        print(f"{i:2}/{len(qs)} {mark} {q['id']:7} {route:12} {r['latency_s']:6.1f}s {'; '.join(r['score']['reasons'])}", flush=True)
    meta["finished"] = time.strftime("%Y-%m-%d %H:%M:%S")
    order = {q["id"]: n for n, q in enumerate(json.loads(Path(a.questions).read_text()))}
    results.sort(key=lambda r: order.get(r["id"], 999))
    path.write_text(json.dumps({"meta": meta, "results": results}, indent=1, ensure_ascii=False))
    print()
    report(results)
    print(f"\nwrote {path}")


def rescore(a):
    p = Path(a.score)
    if not p.is_absolute() and not p.exists():
        p = HERE / a.score
    doc = json.loads(p.read_text())
    by = {q["id"]: q for q in json.loads(Path(a.questions).read_text())}
    doc["results"] = [r for r in doc["results"] if r["id"] in by]
    for r in doc["results"]:
        r["score"] = score(by[r["id"]], r)
    p.write_text(json.dumps(doc, indent=1, ensure_ascii=False))
    report(doc["results"])


def flat(s):
    return re.sub(r"\s+", "", s.replace("�", " ")).lower()


def check(a):
    """Every expected value traces to a file; every gap is still a gap."""
    import sqlite3
    qs = json.loads(Path(a.questions).read_text())
    lib = Path(a.vault) / "library"
    cache, problems = {}, 0

    def contents(rel):
        if rel not in cache:
            f = lib / rel
            if f.suffix == ".pdf":
                cache[rel] = subprocess.run(["pdftotext", str(f), "-"], capture_output=True, text=True, errors="replace").stdout
            else:
                cache[rel] = f.read_text(errors="replace")
            cache[rel] = flat(cache[rel])
        return cache[rel]

    db = sqlite3.connect(f"file:{Path(a.vault).resolve()}/library.db?mode=ro&immutable=1", uri=True)
    # Kiwix refuses a search that spans languages, and one multilingual ZIM
    # makes books.filter.lang fail too, so name each English book as the
    # retriever does.
    batches = ["&books.filter.lang=eng"]
    try:
        cat = urllib.request.urlopen(f"http://127.0.0.1:{a.port}/kiwix/catalog/v2/entries?count=-1", timeout=30).read().decode("utf-8", "replace")
        ids = []
        for entry in cat.split("<entry>")[1:]:
            i, lang = re.search(r"<id>urn:uuid:([^<]+)</id>", entry), re.search(r"<language>([^<]+)</language>", entry)
            name = re.search(r"<name>([^<]+)</name>", entry)
            if i and lang and lang.group(1) == "eng" and not (name and name.group(1).startswith("wiktionary")):
                ids.append(i.group(1))
        # kiwix-serve drops a URL naming a few hundred books: batch them.
        if ids:
            batches = ["".join("&books.id=" + i for i in ids[j:j + 80]) for j in range(0, len(ids), 80)]
    except urllib.error.URLError:
        pass
    for q in qs:
        if q.get("expect_gap"):
            n = db.execute("SELECT count(*) FROM pages WHERE pages MATCH ?", (q["absent"]["fts"],)).fetchone()[0]
            total, titles, kx = 0, [], None
            for books in batches:
                url = f"http://127.0.0.1:{a.port}/kiwix/search?format=xml&pageLength=3" + books + "&pattern=" + urllib.parse.quote(q["absent"]["kiwix"])
                try:
                    body = urllib.request.urlopen(url, timeout=60).read().decode("utf-8", "replace")
                    m = re.search(r"totalResults>(\d+)", body)
                    total += int(m.group(1)) if m else 0
                    titles += re.findall(r"<item>\s*<title>([^<]+)</title>", body)
                except urllib.error.HTTPError as e:
                    kx = f"unreachable ({e}: {e.read()[:160]!r}, url {len(url)} chars)"
                    break
                except urllib.error.URLError as e:
                    kx = f"unreachable ({e})"
                    break
            kx = kx or str(total)
            print(f"{q['id']}: index pages {n}, kiwix {kx}" + (f" e.g. {titles[:6]}" if titles else ""))
            if n or kx not in ("0",):
                print(f"   review: {q['absent']}")
                problems += 1
            continue
        if not q.get("evidence"):
            print(f"{q['id']}: NO EVIDENCE")
            problems += 1
        for e in q.get("evidence", []):
            if flat(e["quote"]) not in contents(e["file"]):
                print(f"{q['id']}: NOT FOUND in {e['file']}: {e['quote']}")
                problems += 1
    print(f"checked {len(qs)} questions, {problems} to review")
    return 1 if problems else 0


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--model", default="auto")
    p.add_argument("--port", type=int, default=8200)
    p.add_argument("--questions", default=str(HERE / "questions.json"))
    p.add_argument("--vault", default=str(ROOT / "vault"))
    p.add_argument("--only", help="comma-separated ids or categories")
    p.add_argument("--timeout", type=float, default=900, help="seconds per question")
    p.add_argument("--out", help="results path, default eval/results-<model>.json")
    p.add_argument("--check", action="store_true", help="verify the test set against disk")
    p.add_argument("--score", help="rescore a results file without calling the server")
    a = p.parse_args()
    if a.check:
        sys.exit(check(a))
    if a.score:
        return rescore(a)
    run(a)


if __name__ == "__main__":
    main()
