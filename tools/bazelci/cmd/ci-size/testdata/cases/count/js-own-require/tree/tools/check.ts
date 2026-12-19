const require = (condition: boolean, message: string) => {
  if (!condition) throw new Error(message);
};
require(1 + 1 === 2, "arithmetic holds");
