#!/usr/bin/env python3
"""Asks the running router for a fixed-length answer per model and prints one JSON
line per model: the route taken, llama-server's own timings, and per-card memory."""
import json, os, re, shutil, statistics, subprocess, sys, threading, time, urllib.error, urllib.request

URL = os.environ.get("REDLINE_URL", "http://127.0.0.1:8088/v1/chat/completions")
PROMPT = "How do I purify river water for drinking without any equipment?"
RUNS = 3


def smi():
    if not shutil.which("nvidia-smi"):
        return []
    q = "index,name,memory.used,memory.total,utilization.gpu"
    out = subprocess.run(["nvidia-smi", f"--query-gpu={q}", "--format=csv,noheader,nounits"],
                         capture_output=True, text=True).stdout
    rows = []
    for line in out.strip().splitlines():
        f = [x.strip() for x in line.split(",")]
        if len(f) == 5:
            rows.append({"gpu": int(f[0]), "name": f[1], "used_mb": float(f[2]), "total_mb": float(f[3]),
                         "util": float(f[4]) if f[4].isdigit() else 0})
    return rows


def llama_args():
    out = subprocess.run(["ps", "-eo", "args"], capture_output=True, text=True).stdout
    return [line for line in out.splitlines() if "llama-server" in line and "--port" in line]


def chat(model):
    body = {"model": model, "messages": [{"role": "user", "content": PROMPT}], "max_tokens": 256,
            "temperature": 0, "ignore_eos": True, "stream": False}
    req = urllib.request.Request(URL, json.dumps(body).encode(), {"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=1200) as r:
        return dict(r.headers), json.load(r)


def offload_lines(model_id):
    try:
        text = open(f"/tmp/redline-{model_id}.log", errors="replace").read()
    except OSError:
        return []
    keep = re.compile(r"offload|CUDA\d|Vulkan\d|using device|fit|failed to|out of memory|error|library", re.I)
    return [line[:160] for line in text.splitlines() if keep.search(line)][-24:]


def bench(model):
    peak = {}
    stop = threading.Event()

    def watch():
        while not stop.wait(0.5):
            for g in smi():
                peak[g["gpu"]] = max(peak.get(g["gpu"], 0), g["util"])

    th = threading.Thread(target=watch, daemon=True)
    th.start()
    t0 = time.time()
    speeds, head, first = [], {}, None
    try:
        for i in range(RUNS):
            head, res = chat(model)
            if i == 0:
                first = time.time() - t0
            speeds.append(res["timings"]["predicted_per_second"])
    except urllib.error.HTTPError as e:
        return {"request": model, "error": e.read().decode(errors="replace")[:400]}
    except Exception as e:
        return {"request": model, "error": repr(e)}
    finally:
        stop.set()
        th.join()
    mid = head.get("X-Redline-Model", "")
    return {"request": model, "model": mid, "reason": head.get("X-Redline-Reason", ""),
            "tok_s": round(statistics.median(speeds), 1), "runs": [round(s, 1) for s in speeds],
            "first_reply_s": round(first, 1), "gpus": smi(), "peak_util": peak, "llama": llama_args(),
            "log": offload_lines(mid)}


for m in sys.argv[1:] or ["auto", "qwen3.5-4b", "gemma-4-12b", "qwen3.6-35b-a3b"]:
    print(json.dumps(bench(m)), flush=True)
