# Wilma Hub

A self-hosted school intelligence and data hub for Finland's Wilma system: multi-language translation, structured triage, scheduled household digests, longitudinal monthly reports, document export, and structured schedule/school feeds for external consumers.

## Language

### Identities & Access

**Wilma Account**:
A single guardian or student credential set bound to a municipal Wilma server, under which one or more Students are accessible.
_Avoid_: Tenant, login, profile, credential

**Student**:
An individual learner discovered under a Wilma Account whose schedule, communications, assessments, and attendance are tracked independently.
_Avoid_: Child, kid, user, pupil

### School Entities

**Schedule Lesson**:
A single timed instructional session for a Student on a specific date, with subject, teacher, and optional room.
_Avoid_: Class, event, timetable item, slot

**Day Plan**:
The derived operational view of a Student's school day, combining Schedule Lessons with any active Schedule Override to provide actual first-lesson start time, last-lesson end time, location override, next upcoming lesson, and total lesson count.
_Avoid_: Daily schedule, timetable summary

**Schedule Override**:
An exception to a Student's nominal timetable on a specific date—such as a later start time, earlier dismissal, field-trip meeting location, or no-school day—extracted from a School Message or Bulletin (or recorded manually) and layered onto the Day Plan without altering raw Wilma timetable rows.
_Avoid_: Timetable hack, ad-hoc schedule

**School Message**:
A direct or group communication received through Wilma's messaging system for a Student, including thread replies and any embedded Event Invitation.
_Avoid_: Email, thread, DM, chat

**Event Invitation**:
A structured sign-up request attached to a School Message (Wilma *Tapahtumakutsu*) offering bookable time slots, capacity limits, and registration deadlines.
_Avoid_: Appointment, RSVP, form, meeting

**Bulletin**:
A school- or class-wide informational notice published in Wilma (*Tiedote*), optionally pinned and optionally accompanied by downloadable attachments.
_Avoid_: News, announcement, post, notice

**Exam**:
A scheduled or completed course examination (*Koe*) for a Student, carrying a date, subject, topic notes, and—once graded—a raw grade and optional verbal feedback.
_Avoid_: Test, quiz, assessment

**Course Assessment**:
A subject or course entry from Wilma's gradebook (*Suoritukset*) recording formal periodic or completed-course evaluations and credit scope.
_Avoid_: Report card, transcript, subject score

**Normalized Score**:
A deterministic numeric projection derived from a raw Finnish grade—either on the 4.0–10.0 Finnish scale or as a 0–100 percentage for point-ratio exams—leaving purely verbal evaluations unprojected so trend averages remain unskewed.
_Avoid_: GPA, grade number, rating

**Homework**:
A subject-specific home study item (*Läksy*) recorded by a teacher for a Student on a given date.
_Avoid_: Assignment, task, exercise

**Lesson Note**:
A teacher-recorded classroom annotation (*Tuntimerkintä*) covering absences, lateness, missing equipment, or positive feedback, classified by sentiment into positive, neutral, concern, or absence.
_Avoid_: Attendance record, remark, incident, violation

**Document Artifact**:
A downloadable binary document sourced from a Bulletin attachment or Wilma printout (*Tuloste*), tracked by content hash so it is exported at most once.
_Avoid_: File, PDF, attachment, receipt

### Intelligence & Delivery

**Triage**:
The staged evaluation of free-text Wilma communications: fast screening for importance, urgency, and required action, followed by translation and structured extraction.
_Avoid_: Filtering, classification, routing

**Actionable Item**:
Any School Message, Event Invitation, Bulletin, or Lesson Note requiring a guardian reply, external sign-up, or absence follow-up, tracked locally for guardian coordination.
_Avoid_: Urgent item, todo, task

**Acknowledgment**:
A local guardian confirmation that an Actionable Item has been handled, visible across household recipients and optionally triggering a read-status update in Wilma when explicitly enabled.
_Avoid_: Read receipt, resolution, archive

**Daily Digest**:
A scheduled household briefing grouped by Student covering newly translated communications, new grades, exams, lesson notes, homework, and the upcoming Day Plan.
_Avoid_: Summary message, newsletter, notification bundle

**Urgent Alert**:
An immediate out-of-band notification triggered outside the Daily Digest for high-urgency events such as unexplained absences, same-day schedule changes, or critical teacher messages.
_Avoid_: Push notification, alarm, interrupt

**Monthly Report**:
A deep longitudinal evaluation generated once per month per Student, synthesizing grade trajectories, exam performance, lesson-note patterns, attendance, and coaching observations.
_Avoid_: Periodic summary, trend email, review

**Delivery Target**:
A configured notification destination (such as a household group or individual guardian target) with its own target language, optional per-Student routing, and quiet-hours rules.
_Avoid_: Channel, recipient, chat, webhook
