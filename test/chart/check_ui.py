#!/usr/bin/env python3
import sys

text = sys.stdin.read() if sys.argv[1] == "-" else open(sys.argv[1], encoding="utf-8").read()
mode = sys.argv[2]

if "kind: Ingress" in text:
    raise SystemExit("chart created an Ingress")

if mode == "disabled":
    if "bookrunner-ui" in text:
        raise SystemExit("disabled chart still has a UI object")
    raise SystemExit(0)

docs = [doc for doc in text.split("\n---\n") if doc.strip()]
policy = ""
for doc in docs:
    if "kind: NetworkPolicy" in doc and "name: bookrunner-ui" in doc:
        policy = doc
        break
if not policy:
    raise SystemExit("UI NetworkPolicy missing")
if "port: 8081" not in policy:
    raise SystemExit("UI NetworkPolicy does not open 8081")
if "ports:" not in policy:
    raise SystemExit("UI NetworkPolicy has a rule without ports")

if mode == "empty":
    if "port: 8080" in policy:
        raise SystemExit("empty from list still opened port 8080")
    if "from:" in policy:
        raise SystemExit("empty from list still rendered a from rule")
elif mode == "filled":
    if policy.count("port: 8080") != 1:
        raise SystemExit("filled from list must open port 8080 once")
    if "app: oauth2-proxy" not in policy:
        raise SystemExit("filled from list was not copied")
else:
    raise SystemExit("unknown mode " + mode)
