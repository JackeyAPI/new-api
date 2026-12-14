# Hourly archive review

This directory contains two incremental patches for the separate billing function and offline boundary tests. It includes no live function settings or credentials. It is not part of the gateway image.

Apply both patches in the order shown below in a disposable copy of the original function directory containing `index.py`, `store.py`, `test_hourly.py` and `test_store.py`. Run the following commands from that copy, with `REVIEW` set to this directory.

```sh
git apply --check "$REVIEW/oss-hourly-512.patch"
git apply "$REVIEW/oss-hourly-512.patch"
git apply --check "$REVIEW/oss-hourly-errors.patch"
git apply "$REVIEW/oss-hourly-errors.patch"
python3 -B -m unittest test_hourly test_store
PYTHONPATH=. python3 -B "$REVIEW/stress.py"
PYTHONPATH=. python3 -B "$REVIEW/stress_compressed.py"
```

The boundary test uses synthetic rows and a simulated HTTP transport. The compressed fixture also validates export scope, row counts, and integrity with a synthetic archive near the size limit. Run the tests sequentially with at least 1 GiB of free temporary disk space. It checks the archive length, digest, record count, readback, and rejection of the first byte beyond the cap. It cannot predict cloud network timeouts.
