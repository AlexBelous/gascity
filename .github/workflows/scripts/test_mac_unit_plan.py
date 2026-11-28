import importlib.util
import pathlib
import unittest

spec = importlib.util.spec_from_file_location("plan", pathlib.Path(__file__).with_name("mac_unit_plan.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class PlanTest(unittest.TestCase):
    def test_exhaustive_disjoint_catalog(self):
        rows = [module.PREFIX + "/cmd/gc", module.HEAVY, module.PREFIX + "/internal/api", module.PREFIX + "/internal/beads"]
        matrix = module.plan("\n".join(rows))["include"]
        parts = [set(row["packages"].split()) for row in matrix]
        self.assertFalse(parts[0] & parts[1])
        self.assertEqual(parts[0] | parts[1], set(rows) - {module.PREFIX + "/cmd/gc"})

    def test_invalid_catalog(self):
        for text in ("", module.HEAVY, module.HEAVY + "\n" + module.PREFIX + "/internal/api", module.HEAVY + "\n" + module.HEAVY, module.HEAVY + "\nexternal", module.HEAVY + "\n" + module.PREFIX + "/../bad"):
            with self.assertRaises(ValueError):
                module.plan(text)


if __name__ == "__main__":
    unittest.main()
