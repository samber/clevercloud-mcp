package accounts

// SetAfterReadToken runs f between Disconnect's token read and its delete.
func (s *Service) SetAfterReadToken(f func()) { s.afterReadToken = f }
