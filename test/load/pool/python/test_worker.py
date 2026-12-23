"""python3 -m unittest: an answer for somebody else fails the client"""
import collections, io, unittest

from worker import judge, report, subject


class Worker(unittest.TestCase):
    def test_judge(self):
        for check, sub, area, rows, error, ok, wrong in [
            ("me", "a", "", [("a",)], None, True, False),
            ("me", "a", "", [("a",), ("b",)], None, False, True),
            ("area", "a", "eu", [("a", "eu")], None, True, False),
            ("area", "a", "eu", [("a", "eu"), ("a", "us")], None, False, True),
            ("me", "a", "", [], None, False, False),
            ("me", "", "", [("",)], None, False, False),
            ("!sales", "a", "", [], ValueError("no sales"), True, False),
            ("!sales", "a", "", [("a",)], None, False, True),
            ("me", "a", "", [], ValueError("timeout"), False, False),
        ]:
            self.assertEqual(judge(check, sub, area, rows, error)[:2], (ok, wrong), (check, rows, error))

    def test_report(self):
        none = collections.defaultdict(collections.Counter)
        times = collections.defaultdict(list)
        self.assertFalse(report({}, times, none, io.StringIO()))
        self.assertFalse(report({"a": collections.Counter(ok=9, fail=1, wrong=1)}, times, none, io.StringIO()))
        self.assertTrue(report({"a": collections.Counter(ok=9)}, times, none, io.StringIO()))

    def test_subject(self):
        self.assertEqual(subject("e30.eyJzdWIiOiJ1LTEifQ.x"), "u-1")
        self.assertEqual(subject("nonsense"), "")


if __name__ == "__main__":
    unittest.main()
