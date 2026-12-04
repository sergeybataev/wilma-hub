package notifier

import (
	"strings"
	"testing"

	"github.com/sergeybataev/wilma-hub/internal/store"
)

func TestRenderDigestHTML_RussianWithFinnishOriginalsInParens(t *testing.T) {
	msg := DailyDigestMessage{
		Date:     "2026-12-04",
		Language: "ru",
		Payloads: []store.DigestPayload{
			{
				Student: store.Student{FullName: "Test Learner", ClassName: "9A"},
				Messages: []store.MessageView{
					{
						Subject:           "Kielten päättöarviointi",
						TranslatedSubject: "Итоговое оценивание по языкам",
						SenderName:        "Teacher A",
						Summary:           "Краткое резюме.",
						Urgency:           "NORMAL",
					},
				},
				Bulletins: []store.BulletinView{
					{
						Title:           "Influenssarokotuksista",
						TranslatedTitle: "О прививках от гриппа",
						Summary:         "Вакцинация пройдёт на следующей неделе.",
					},
				},
				NewGrades: []store.ExamView{
					{
						Date:              "2026-12-02",
						Subject:           "Matematiikka",
						SubjectTranslated: "Математика",
						Name:              "",
						GradeRaw:          "9+",
					},
					{
						Date:              "2026-12-03",
						Subject:           "Biologia",
						SubjectTranslated: "Биология",
						Name:              "Biologian koe",
						NameTranslated:    "Контрольная по биологии",
						GradeRaw:          "10",
					},
				},
				UpcomingExams: []store.ExamView{
					{
						Date:              "2026-12-14",
						Subject:           "Ruotsi, B1",
						SubjectTranslated: "Шведский язык, B1",
						Name:              "",
					},
					{
						Date:              "2026-12-16",
						Subject:           "Biologia",
						SubjectTranslated: "Биология",
						Name:              "Biologian koe",
						NameTranslated:    "Контрольная по биологии",
					},
				},
				Homework: []store.HomeworkView{
					{
						Date:              "2026-12-04",
						Subject:           "Terveystieto",
						SubjectTranslated: "Основы здоровья",
						HomeworkRaw:       "-",
					},
					{
						Date:               "2026-12-04",
						Subject:            "Biologia",
						SubjectTranslated:  "Биология",
						HomeworkRaw:        "Lue kpl 13",
						HomeworkTranslated: "Прочитайте главу 13",
					},
				},
			},
		},
	}

	got := RenderDigestHTML(msg)

	mustContain := []string{
		"Дайджест Wilma — 2026-12-04",
		"Сообщения:",
		"Итоговое оценивание по языкам (Kielten päättöarviointi)",
		"Объявления:",
		"О прививках от гриппа (Influenssarokotuksista)",
		"Новые оценки:",
		"Математика (Matematiikka): <b>9+</b> [2026-12-02]",
		"Биология (Biologia) — Контрольная по биологии (Biologian koe): <b>10</b> [2026-12-03]",
		"Ближайшие контрольные:",
		"2026-12-14 — Шведский язык, B1 (Ruotsi, B1)\n",
		"2026-12-16 — Биология (Biologia) — Контрольная по биологии (Biologian koe)",
		"Домашние задания:",
		"Биология (Biologia) [2026-12-04]: Прочитайте главу 13 (Lue kpl 13)",
	}
	for _, want := range mustContain {
		if !strings.Contains(got, want) {
			t.Errorf("rendered digest missing %q\n--- got ---\n%s", want, got)
		}
	}
	if strings.Contains(got, "()") {
		t.Errorf("rendered digest must not contain empty parentheses (): %s", got)
	}
	if strings.Contains(got, "Основы здоровья") {
		t.Errorf("placeholder '-' homework should have been skipped: %s", got)
	}
}
