package asof

const NewestEventIDStatement = `select max(id) from events`
