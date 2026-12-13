# Why a card is declined

A Fernpay card can be declined for one of these reasons. The transaction's `decline_reason` says which.

- `merchant_category_blocked`: the company's finance admin blocked this kind of merchant (for example
  rideshare or gambling) on this card. Only a finance admin can unblock it: in the Fernpay app, open
  Cards, choose the card, then Spend controls, and turn the category back on. The employee can ask their
  admin with the "Request access" button on the declined transaction.
- `over_monthly_limit`: the purchase would take the card past its monthly limit. A finance admin can raise
  the limit (see card limits), or the employee can wait until the limit resets on the 1st of the month.
- `card_frozen`: the card was frozen, usually because it was reported lost. See lost cards.
- `suspected_fraud`: Fernpay's fraud check held the purchase. The cardholder gets a text to confirm it;
  once they confirm, they can retry the purchase.

A declined transaction is never charged. Retrying after the cause is fixed is safe.
