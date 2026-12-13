# Hourly archive review

This directory contains an incremental patch for the separate billing function and an offline boundary test. It includes no live function settings or credentials. It is not part of the gateway image.

Apply the patch in a disposable copy of the original function directory containing `index.py`, `store.py`, `test_hourly.py` and `test_store.py`. Run the following commands from that copy, with `REVIEW` set to this directory.

```sh
git apply --check "$REVIEW/oss-hourly-512.patch"
git apply "$REVIEW/oss-hourly-512.patch"
python3 -B -m unittest test_hourly test_store
PYTHONPATH=. python3 -B "$REVIEW/stress.py"
```

The boundary test uses synthetic rows and a simulated HTTP transport. Allow at least 512 MiB of free temporary disk space. It checks the archive length, digest, record count, readback, and rejection of the first byte beyond the cap. It cannot predict cloud network timeouts.
