// The genres picked in Discover, and whether their picker is open: shared by Media's header, where the button is,
// and Discover, which shows the picker and what's in those genres. They carry on for this visit.
export const genres = $state({ picked: [], open: false });

// What Media shows: everything ("all"), films, series, or anime only. It carries between Discover, Library and Search
// for this visit.
export const view = $state({ filter: "all" });
