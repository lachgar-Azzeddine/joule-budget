"""Idle power estimates from normal-use-28d.csv. Usage: python3 analyze.py"""
import csv
import statistics as st
from pathlib import Path

rows = list(csv.DictReader(open(Path(__file__).parent / "normal-use-28d.csv")))


def intercept(x, y):
    mx, my = st.mean(x), st.mean(y)
    slope = sum((a - mx) * (b - my) for a, b in zip(x, y)) / sum((a - mx) ** 2 for a in x)
    base = my - slope * mx
    r2 = 1 - sum((b - base - slope * a) ** 2 for a, b in zip(x, y)) / sum((b - my) ** 2 for b in y)
    return base, r2


for usage, watts in (("usage_reading", "watts_reading"), ("usage_avg", "watts_avg"), ("usage_avg", "watts_from_energy")):
    x, y = [float(r[usage]) for r in rows], [float(r[watts]) for r in rows]
    print(f"{watts}: lowest {min(y):.1f} W, 5th percentile {sorted(y)[len(y) // 20]:.1f} W, lowest usage {min(x):.1%}")
    for n in (1, 5, 15, 60):
        xs = [st.mean(x[i:i + n]) for i in range(0, len(x) - n + 1, n)]
        ys = [st.mean(y[i:i + n]) for i in range(0, len(y) - n + 1, n)]
        base, r2 = intercept(xs, ys)
        print(f"  {n:>2}-minute averages: intercept {base:.1f} W (R2 {r2:.2f})")
