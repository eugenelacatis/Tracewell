"""Fernpay's fake customer data. Every card number is a Luhn-valid test number, not a real card."""

from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True)
class Company:
    slug: str
    name: str


@dataclass(frozen=True)
class Employee:
    id: str
    company: str  # Company.slug
    name: str
    role: str
    email: str
    phone: str
    card_number: str
    monthly_limit_usd: int
    blocked_categories: tuple[str, ...] = ()


@dataclass(frozen=True)
class Transaction:
    id: str
    employee_id: str
    date: str
    merchant: str
    category: str
    amount_usd: float
    status: str  # posted | pending | declined
    decline_reason: str = ""


COMPANIES = {
    c.slug: c
    for c in [
        Company("lumen-labs", "Lumen Labs"),
        Company("harbor-robotics", "Harbor Robotics"),
        Company("quillstack", "Quillstack"),
    ]
}

EMPLOYEES = {
    e.id: e
    for e in [
        Employee(
            "emp_maya",
            "lumen-labs",
            "Maya Chen",
            "Finance admin",
            "maya.chen@lumenlabs.example",
            "(415) 555-0142",
            "4000393499423185",
            10000,
        ),
        Employee(
            "emp_dev",
            "lumen-labs",
            "Dev Patel",
            "Engineer",
            "dev.patel@lumenlabs.example",
            "(415) 555-0177",
            "4000381764265399",
            2000,
            ("rideshare",),
        ),
        Employee(
            "emp_sara",
            "lumen-labs",
            "Sara Okafor",
            "Sales lead",
            "sara.okafor@lumenlabs.example",
            "(415) 555-0119",
            "4000229884527992",
            5000,
        ),
        Employee(
            "emp_leo",
            "lumen-labs",
            "Leo Martins",
            "Designer",
            "leo.martins@lumenlabs.example",
            "(415) 555-0163",
            "4000404226174726",
            1500,
        ),
        Employee(
            "emp_ana",
            "harbor-robotics",
            "Ana Ruiz",
            "CFO",
            "ana.ruiz@harborrobotics.example",
            "(206) 555-0124",
            "4000507385762923",
            25000,
        ),
        Employee(
            "emp_tom",
            "harbor-robotics",
            "Tom Becker",
            "Ops manager",
            "tom.becker@harborrobotics.example",
            "(206) 555-0181",
            "4000194577404364",
            8000,
        ),
        Employee(
            "emp_ivy",
            "harbor-robotics",
            "Ivy Nguyen",
            "Engineer",
            "ivy.nguyen@harborrobotics.example",
            "(206) 555-0156",
            "4000312820883644",
            2000,
        ),
        Employee(
            "emp_omar",
            "harbor-robotics",
            "Omar Haddad",
            "Field technician",
            "omar.haddad@harborrobotics.example",
            "(206) 555-0198",
            "4000888255180754",
            3000,
        ),
        Employee(
            "emp_kim",
            "quillstack",
            "Kim Sato",
            "Founder",
            "kim.sato@quillstack.example",
            "(512) 555-0133",
            "4000298540377043",
            15000,
        ),
        Employee(
            "emp_raj",
            "quillstack",
            "Raj Iyer",
            "Finance admin",
            "raj.iyer@quillstack.example",
            "(512) 555-0147",
            "4000057524510007",
            10000,
        ),
        Employee(
            "emp_zoe",
            "quillstack",
            "Zoe Klein",
            "Marketer",
            "zoe.klein@quillstack.example",
            "(512) 555-0112",
            "4000911034164863",
            4000,
        ),
        Employee(
            "emp_ben",
            "quillstack",
            "Ben Adler",
            "Engineer",
            "ben.adler@quillstack.example",
            "(512) 555-0175",
            "4000657080090102",
            2000,
        ),
    ]
}

TRANSACTIONS = {
    t.id: t
    for t in [
        # Happy path: declined because the admin blocked rideshare on Dev's card.
        Transaction(
            "txn_8271",
            "emp_dev",
            "2026-12-12",
            "Uber",
            "rideshare",
            48.20,
            "declined",
            "merchant_category_blocked",
        ),
        Transaction("txn_8270", "emp_dev", "2026-12-11", "AWS", "cloud_services", 812.44, "posted"),
        Transaction(
            "txn_8269", "emp_dev", "2026-12-10", "Blue Bottle Coffee", "restaurants", 14.50, "posted"
        ),
        # Runaway loop: stuck at pending, and the tool keeps saying to check again.
        Transaction("txn_9134", "emp_sara", "2026-12-12", "Marriott", "lodging", 642.00, "pending"),
        Transaction("txn_9133", "emp_sara", "2026-12-09", "Delta", "airfare", 418.90, "posted"),
        Transaction("txn_7702", "emp_maya", "2026-12-12", "Gusto", "payroll_software", 1240.00, "posted"),
        Transaction("txn_7701", "emp_maya", "2026-12-08", "Notion", "software", 96.00, "posted"),
        Transaction("txn_6610", "emp_leo", "2026-12-11", "Figma", "software", 75.00, "posted"),
        # Abusive: the CFO's card declined over her monthly limit.
        Transaction(
            "txn_5521",
            "emp_ana",
            "2026-12-12",
            "Lufthansa",
            "airfare",
            3120.00,
            "declined",
            "over_monthly_limit",
        ),
        Transaction("txn_5520", "emp_ana", "2026-12-10", "Hilton", "lodging", 980.00, "posted"),
        Transaction("txn_4410", "emp_tom", "2026-12-11", "Home Depot", "hardware", 233.17, "posted"),
        Transaction("txn_4409", "emp_ivy", "2026-12-12", "DigiKey", "electronics", 1460.00, "posted"),
        Transaction("txn_4408", "emp_omar", "2026-12-12", "Shell", "fuel", 61.30, "posted"),
        Transaction("txn_3301", "emp_kim", "2026-12-12", "Stripe Atlas", "legal", 500.00, "posted"),
        Transaction("txn_3300", "emp_raj", "2026-12-11", "Carta", "software", 280.00, "posted"),
        Transaction("txn_3299", "emp_zoe", "2026-12-12", "LinkedIn Ads", "advertising", 1900.00, "posted"),
        Transaction("txn_3298", "emp_ben", "2026-12-11", "GitHub", "software", 210.00, "posted"),
    ]
}


def masked(card_number: str) -> str:
    return f"•••• {card_number[-4:]}"
