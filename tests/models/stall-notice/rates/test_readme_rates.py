import unittest

import measure
import readme_rates


class ReadmeRateTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = (measure.HERE.parent / "README.md").read_text()
        cls.actual = measure.summarize(measure.HERE)

    def test_printed_result_cells_match_measurements(self):
        self.assertEqual(readme_rates.check(self.text, self.actual), 8)

    def test_one_changed_number_in_each_result_cell_is_refused(self):
        rows = [line for line in self.text.splitlines() if line.startswith("| ") and line.split("|")[1].strip() in readme_rates.RESULTS]
        self.assertEqual(len(rows), 8)
        for row in rows:
            cells = row.split("|")
            quantity = cells[1].strip()
            with self.subTest(quantity=quantity):
                cell = cells[3]
                number = readme_rates.NUMBER.search(cell)
                self.assertIsNotNone(number)
                cells[3] = cell[:number.start()] + "999999" + cell[number.end():]
                mutated = self.text.replace(row, "|".join(cells), 1)
                with self.assertRaisesRegex(ValueError, "README rate cell"):
                    readme_rates.check(mutated, self.actual)

    def test_no_readable_rates_table_is_not_a_pass(self):
        with self.assertRaisesRegex(ValueError, "UNKNOWN"):
            readme_rates.check("no table", self.actual)


if __name__ == "__main__":
    unittest.main()
