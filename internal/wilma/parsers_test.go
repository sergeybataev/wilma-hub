package wilma

import (
	"testing"
	"time"
)

func TestParseAttendanceHTML(t *testing.T) {
	html := `
	<table>
	  <tr><td class="at-tp1"></td><td>Selvittämätön poissaolo</td></tr>
	  <tr><td class="at-tp2"></td><td>Myöhästyminen</td></tr>
	</table>
	<table>
	  <thead>
	    <tr><th>Päivä</th><th>Pvm</th><th colspan="2">8</th><th colspan="2">9</th></tr>
	  </thead>
	  <tbody>
	    <tr>
	      <td>Ke</td>
	      <td>2.12.2026</td>
	      <td colspan="2" class="at-tp1" title="MA_71; Selvittämätön poissaolo /Virtanen Matti">VM</td>
	      <td colspan="2" class="at-tp-other" title="EN_71; Kiitos; Hyvää työtä tunnilla /Korhonen Anna"><small>Kiitos</small></td>
	    </tr>
	  </tbody>
	</table>`
	notes := parseAttendanceHTML(html)
	if len(notes) != 2 {
		t.Fatalf("got %d notes, want 2", len(notes))
	}
	if notes[0].Date != "2026-12-02" || notes[0].Start != "08:00" || notes[0].Subject != "MA_71" || notes[0].TypeLabel != "Selvittämätön poissaolo" {
		t.Fatalf("unexpected note[0]: %+v", notes[0])
	}
	if notes[1].Start != "09:00" || notes[1].TypeLabel != "Kiitos" || notes[1].Note != "Hyvää työtä tunnilla" {
		t.Fatalf("unexpected note[1]: %+v", notes[1])
	}
}

func TestParsePastExamsHTML(t *testing.T) {
	html := `
	<table id="examtable">
	  <tr><th>Nähty</th><th>Pvm</th><th>Opettaja</th><th>Koe</th><th>Lisätiedot</th><th>Arvosana</th><th>Sanallinen arvio</th></tr>
	  <tr>
	    <td>3.12.2026</td>
	    <td>1.12.2026</td>
	    <td><a class="profile-link" title="Virtanen Matti">VM</a></td>
	    <td>Verbikoe 4 : RUB1_ Ruotsin kieli RUB1_91 : Ruotsin kieli, B1</td>
	    <td>Kappaleet 3-4</td>
	    <td>9½</td>
	    <td>Hieno suoritus!</td>
	  </tr>
	</table>`
	exams := parsePastExamsHTML(html)
	if len(exams) != 1 {
		t.Fatalf("got %d exams, want 1", len(exams))
	}
	e := exams[0]
	if e.Date != "2026-12-01" || e.Grade != "9½" || e.Subject != "Ruotsin kieli, B1" || e.SubjectCode != "RUB1_91" || e.VerbalGrade != "Hieno suoritus!" {
		t.Fatalf("unexpected exam: %+v", e)
	}
}

func TestParseGradebookHTML(t *testing.T) {
	html := `
	<table><tbody>
	  <tr class="level1"><td>Matematiikka</td><td></td><td></td><td></td></tr>
	  <tr class="level2"><td>MA_81 Matematiikka 8</td><td>8+</td><td>3 vvt</td><td>29.5.2026</td></tr>
	</tbody></table>`
	rows := parseGradebookHTML(html)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	if rows[0].SubjectName != "Matematiikka" || rows[0].CourseCode != "MA_81" || rows[0].Grade != "8+" || rows[0].CompletedDate != "2026-05-29" {
		t.Fatalf("unexpected gradebook row: %+v", rows[0])
	}
}

func TestGenerateTOTP(t *testing.T) {
	// RFC 6238 SHA1 test vector: secret "12345678901234567890" (base32: GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ) at t=59 => 287082
	code, err := generateTOTP("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", time.Unix(59, 0))
	if err != nil {
		t.Fatal(err)
	}
	if code != "287082" {
		t.Fatalf("got %q, want 287082", code)
	}
}
