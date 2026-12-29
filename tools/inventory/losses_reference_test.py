"""Every single loss of the reference is named by the comparison."""

import unittest

from inventory import losses


class LossesTests(losses.Scenes):
    def test_every_single_loss_is_named_and_none_passes(self):
        self.hold("reference")


if __name__ == "__main__":
    unittest.main()
