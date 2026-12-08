package ui

func (t *Table) SetInitialSelection(id string) {
	t.initialSelection = id
}

func (t *Table) forkSelectInitialRow() {
	if t.initialSelection == "" {
		return
	}
	for row := 1; row < t.GetRowCount(); row++ {
		if id, ok := t.GetRowID(row); ok && id == t.initialSelection {
			t.initialSelection = ""
			t.SelectRow(row, 0, true)
			return
		}
	}
}
