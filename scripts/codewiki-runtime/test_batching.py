import unittest
from types import SimpleNamespace

from codewiki.src.be.cluster_modules import _cluster_batch_fits, partition_leaf_nodes_by_structure
from codewiki.src.be.utils import count_tokens


class BatchingTests(unittest.TestCase):
    def test_each_batch_meets_budgets_and_preserves_every_entry(self):
        config = SimpleNamespace(max_tokens=32768, max_leaf_nodes_per_cluster=600)
        nodes = {
            f"src/one.ts::{'long_name_' * (i % 15 + 1)}{i}": SimpleNamespace(relative_path="src/one.ts")
            for i in range(220)
        }
        batches = partition_leaf_nodes_by_structure(list(reversed(nodes)), nodes,
            lambda ids: _cluster_batch_fits(ids, config, "prefix " + "\n".join(ids)))
        self.assertGreater(len(batches), 1)
        self.assertCountEqual([node for batch in batches for node in batch], list(nodes))
        for batch in batches:
            self.assertLessEqual(len(batch), 64)
            self.assertLessEqual(count_tokens("\n".join(batch)), 1200)
        again = partition_leaf_nodes_by_structure(list(nodes), nodes,
            lambda ids: _cluster_batch_fits(ids, config, "prefix " + "\n".join(ids)))
        self.assertEqual(batches, again)

    def test_full_prompt_budget_includes_existing_module_tree(self):
        config = SimpleNamespace(max_tokens=32768, max_leaf_nodes_per_cluster=600)
        self.assertFalse(_cluster_batch_fits(["id"], config, "very long prompt " * 10000))

    def test_indivisible_oversized_entry_is_an_explicit_error(self):
        nodes = {"oversized": SimpleNamespace(relative_path="src/one.ts")}
        with self.assertRaisesRegex(ValueError, "cannot fit"):
            partition_leaf_nodes_by_structure(list(nodes), nodes, lambda _: False)


if __name__ == "__main__":
    unittest.main()
