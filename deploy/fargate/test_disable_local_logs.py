"""Offline checks for the logging-only Fargate task edit. No cloud SDK needed."""
import copy
import json
from pathlib import Path
import subprocess
import unittest

FILTER = Path(__file__).with_name("disable-local-logs.jq")
TASK = {
    "requiresCompatibilities": ["FARGATE"],
    "containerDefinitions": [
        {"name": "new-api", "image": "example.invalid/app:review",
         "logConfiguration": {"logDriver": "awslogs", "options": {"mode": "non-blocking"}},
         "stopTimeout": 120, "environment": [{"name": "EXAMPLE", "value": "untouched"}]}
    ],
}


def run_filter(task):
    return subprocess.run(["jq", "-e", "-f", str(FILTER)], input=json.dumps(task),
                          capture_output=True, text=True, check=False)


class LocalLogsTest(unittest.TestCase):
    def test_only_command_changes_and_second_run_is_safe(self):
        expected = copy.deepcopy(TASK)
        expected["containerDefinitions"][0]["command"] = ["--log-dir="]
        for task in (TASK, expected):
            result = run_filter(task)
            self.assertEqual(result.returncode, 0)
            self.assertEqual(json.loads(result.stdout), expected)

    def test_unexpected_layout_is_rejected(self):
        container = TASK["containerDefinitions"][0]
        for mutation in ({"requiresCompatibilities": ["EC2"]},
                         {"containerDefinitions": [container, container]},
                         {"containerDefinitions": []}):
            self.assertNotEqual(run_filter({**TASK, **mutation}).returncode, 0)
        for patch in ({"name": "other"}, {"logConfiguration": {"logDriver": "json-file"}},
                      {"entryPoint": ["/bin/sh"]}, {"command": ["--existing"]}):
            task = {**TASK, "containerDefinitions": [{**container, **patch}]}
            self.assertNotEqual(run_filter(task).returncode, 0)


if __name__ == "__main__":
    unittest.main()
