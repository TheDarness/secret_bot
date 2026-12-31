#!/usr/bin/env python3
"""Політика блокування SAST (ЛР №12). Код 0 — можна доставляти; 1 — є знахідки/розбіжність охоплення/нові придушення;
2 — помилка аналізатора або немає звіту. Код 0 самого gosec не довіряється: перевіряється звіт."""
import json
import sys

report, expected_files, max_nosec = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
try:
    with open(report, encoding="utf-8") as f:
        data = json.load(f)
except (OSError, ValueError) as e:
    print(f"ПОМИЛКА: звіт gosec недоступний або пошкоджений: {e}")
    sys.exit(2)

stats = data.get("Stats", {})
errors = data.get("Golang errors") or {}
issues = data.get("Issues") or []
print(f"gosec {data.get('GosecVersion')}: файлів {stats.get('files')} (очікувано {expected_files}), "
      f"рядків {stats.get('lines')}, #nosec {stats.get('nosec')} (дозволено {max_nosec}), знахідок {len(issues)}, помилок аналізу {len(errors)}")

if errors:
    print("ПОМИЛКИ АНАЛІЗУ: перевірку не виконано")
    for path, errs in errors.items():
        print(f"  {path}: {errs}")
    sys.exit(2)
if stats.get("files", 0) <= 0:
    print("НУЛЬ перевірених файлів: це не успіх")
    sys.exit(2)
if stats.get("files") != expected_files:
    print("ОХОПЛЕННЯ НЕ ПІДТВЕРДЖЕНО: кількість оброблених файлів не збігається з go list")
    sys.exit(1)
if stats.get("nosec", 0) > max_nosec:
    print("НОВІ ПРИДУШЕННЯ: кількість #nosec перевищує дозволену; додайте запис у docs/security/suppressions.md і підніміть MAX_NOSEC в тому самому PR")
    sys.exit(1)
if issues:
    for i in issues:
        print(f"  {i['rule_id']} {i['file']}:{i['line']} {i['details']}")
    sys.exit(1)
print("SAST: відкритих знахідок немає, охоплення підтверджено")
